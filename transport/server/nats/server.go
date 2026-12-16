// Package nats 提供面向 NATS JetStream Durable Pull Consumer 的非泛型批消费 Kratos transport.Server 实现。
package nats

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	natspb "github.com/Servora-Kit/servora/api/go/servora/infra/nats/v1"
	infranats "github.com/Servora-Kit/servora/infra/nats"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

var _ transport.Server = (*Server)(nil)

type boundSubscription struct {
	stream   string
	consumer string
	handle   jetstream.Consumer
	handler  BatchHandler
}

// Server 持续从绑定的 JetStream Durable Pull Consumer 拉取并聚批处理消息，
// 仅在 BatchHandler 返回 nil 后显式 Ack；失败时按 retryBackoff 执行 NakWithDelay 重投。
type Server struct {
	conn          *nats.Conn
	closedCh      <-chan struct{}
	subs          []boundSubscription
	batchSize     int
	flushInterval time.Duration
	retryBackoff  time.Duration
	stopTimeout   time.Duration
	log           *slog.Logger

	mu        sync.Mutex
	started   bool
	runCancel context.CancelFunc
	stopCtx   context.Context
	done      chan struct{}
	tailErr   error
	closeOnce sync.Once
}

// NewServer 校验 NATS 连通性、JetStream 可用性并绑定全部订阅后返回可运行的 transport.Server。
func NewServer(cfg *natspb.NATS, opts ...ServerOption) (*Server, error) {
	if cfg == nil {
		return nil, errors.New("nats server: config must not be nil")
	}

	o := &serverOptions{
		batchSize:     defaultBatchSize,
		flushInterval: defaultFlushInterval,
		retryBackoff:  defaultRetryBackoff,
		stopTimeout:   defaultStopTimeout,
	}
	for _, opt := range opts {
		opt(o)
	}

	if o.batchSize <= 0 {
		return nil, fmt.Errorf("nats server: batch_size must be positive, got %d", o.batchSize)
	}
	if o.flushInterval <= 0 {
		return nil, fmt.Errorf("nats server: flush_interval must be positive, got %s", o.flushInterval)
	}
	if o.retryBackoff < 0 {
		return nil, fmt.Errorf("nats server: retry_backoff must not be negative, got %s", o.retryBackoff)
	}
	if o.stopTimeout <= 0 {
		return nil, fmt.Errorf("nats server: stop_timeout must be positive, got %s", o.stopTimeout)
	}
	if len(o.subscriptions) == 0 {
		return nil, errors.New("nats server: at least one subscription is required")
	}

	seen := make(map[string]struct{}, len(o.subscriptions))
	for _, sub := range o.subscriptions {
		streamName := strings.TrimSpace(sub.Stream)
		consumerName := strings.TrimSpace(sub.Consumer)
		if streamName == "" {
			return nil, errors.New("nats server: subscription stream must not be empty")
		}
		if consumerName == "" {
			return nil, fmt.Errorf("nats server: subscription consumer for stream %q must not be empty", streamName)
		}
		if sub.Handler == nil {
			return nil, fmt.Errorf("nats server: handler for %s/%s must not be nil", streamName, consumerName)
		}
		if strings.TrimSpace(sub.FilterSubject) != "" && len(sub.FilterSubjects) > 0 {
			return nil, fmt.Errorf("nats server: %s/%s cannot set both filter_subject and filter_subjects", streamName, consumerName)
		}
		key := streamName + "/" + consumerName
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("nats server: duplicate subscription %q", key)
		}
		seen[key] = struct{}{}
	}

	log := o.logger
	if log == nil {
		log = slog.Default()
	}
	log = log.With("scope", "transport/server/nats")

	var closedOnce sync.Once
	closedCh := make(chan struct{})
	extraConnOpts := make([]nats.Option, 0, len(o.connOpts)+1)
	extraConnOpts = append(extraConnOpts, o.connOpts...)
	extraConnOpts = append(extraConnOpts, nats.ClosedHandler(func(*nats.Conn) {
		closedOnce.Do(func() { close(closedCh) })
	}))

	connOpts, err := infranats.BuildOptions(cfg, extraConnOpts...)
	if err != nil {
		return nil, err
	}
	nc, err := nats.Connect(strings.Join(cfg.GetUrls(), ","), connOpts...)
	if err != nil {
		return nil, fmt.Errorf("nats server: connect: %w", err)
	}

	timeout := infranats.DefaultTimeout
	if d := cfg.GetTimeout(); d != nil && d.AsDuration() > 0 {
		timeout = d.AsDuration()
	}

	jsOpts := make([]jetstream.JetStreamOpt, 0, len(o.jsOpts)+1)
	jsOpts = append(jsOpts, jetstream.WithDefaultTimeout(timeout))
	jsOpts = append(jsOpts, o.jsOpts...)

	js, err := jetstream.New(nc, jsOpts...)
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("nats server: create jetstream: %w", err)
	}

	probeCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if _, err := js.AccountInfo(probeCtx); err != nil {
		nc.Close()
		return nil, fmt.Errorf("nats server: verify jetstream: %w", err)
	}

	bound := make([]boundSubscription, 0, len(o.subscriptions))
	for _, sub := range o.subscriptions {
		streamName := strings.TrimSpace(sub.Stream)
		consumerName := strings.TrimSpace(sub.Consumer)

		stream, err := js.Stream(probeCtx, streamName)
		if err != nil {
			if errors.Is(err, jetstream.ErrStreamNotFound) && sub.StreamConfig != nil {
				streamCfg := *sub.StreamConfig
				streamCfg.Name = streamName
				stream, err = js.CreateStream(probeCtx, streamCfg)
			}
			if err != nil {
				nc.Close()
				return nil, fmt.Errorf("nats server: ensure stream %q: %w", streamName, err)
			}
		}

		var consumerCfg jetstream.ConsumerConfig
		if sub.ConsumerConfig != nil {
			consumerCfg = *sub.ConsumerConfig
		}
		consumerCfg.Durable = consumerName
		consumerCfg.Name = consumerName
		consumerCfg.AckPolicy = jetstream.AckExplicitPolicy
		if fs := strings.TrimSpace(sub.FilterSubject); fs != "" {
			consumerCfg.FilterSubject = fs
			consumerCfg.FilterSubjects = nil
		} else if len(sub.FilterSubjects) > 0 {
			consumerCfg.FilterSubject = ""
			consumerCfg.FilterSubjects = slices.Clone(sub.FilterSubjects)
		}

		cons, err := stream.CreateOrUpdateConsumer(probeCtx, consumerCfg)
		if err != nil {
			nc.Close()
			return nil, fmt.Errorf("nats server: bind consumer %s/%s: %w", streamName, consumerName, err)
		}

		bound = append(bound, boundSubscription{
			stream:   streamName,
			consumer: consumerName,
			handle:   cons,
			handler:  sub.Handler,
		})
	}

	return &Server{
		conn:          nc,
		closedCh:      closedCh,
		subs:          bound,
		batchSize:     o.batchSize,
		flushInterval: o.flushInterval,
		retryBackoff:  o.retryBackoff,
		stopTimeout:   o.stopTimeout,
		log:           log,
		done:          make(chan struct{}),
	}, nil
}

// Start 启动全部订阅的批消费循环并阻塞直至 Stop 被调用或 ctx 取消。
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("nats server: already started")
	}
	runCtx, runCancel := context.WithCancel(ctx)
	s.started = true
	s.runCancel = runCancel
	s.mu.Unlock()

	defer func() {
		runCancel()
		s.closeConn()
		close(s.done)
	}()

	names := make([]string, len(s.subs))
	for i, sub := range s.subs {
		names[i] = sub.stream + "/" + sub.consumer
	}
	s.log.InfoContext(ctx, "starting nats jetstream consumer server", "subscriptions", names)

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		tailErrs []error
	)
	for _, sub := range s.subs {
		wg.Add(1)
		go func(bs boundSubscription) {
			defer wg.Done()
			if err := s.consumeSubscription(runCtx, bs); err != nil {
				errMu.Lock()
				tailErrs = append(tailErrs, err)
				errMu.Unlock()
			}
		}(sub)
	}
	wg.Wait()

	if len(tailErrs) > 0 {
		s.mu.Lock()
		s.tailErr = errors.Join(tailErrs...)
		s.mu.Unlock()
	}
	return nil
}

// Stop 停止拉取新消息，在有界上下文内排空已缓冲尾批并关闭连接。
func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	started := s.started
	if started && s.stopCtx == nil {
		base := context.WithoutCancel(ctx)
		if deadline, ok := ctx.Deadline(); ok {
			var cancel context.CancelFunc
			base, cancel = context.WithDeadline(base, deadline)
			defer cancel()
		}
		s.stopCtx = base
	}
	cancel := s.runCancel
	s.mu.Unlock()

	if !started {
		s.closeConn()
		return nil
	}
	cancel()

	select {
	case <-s.done:
	case <-ctx.Done():
		return ctx.Err()
	}

	s.mu.Lock()
	err := s.tailErr
	s.mu.Unlock()
	return err
}

func (s *Server) consumeSubscription(ctx context.Context, bs boundSubscription) error {
	subLog := s.log.With("stream", bs.stream, "consumer", bs.consumer)

	iter, err := bs.handle.Messages(jetstream.PullMaxMessages(max(s.batchSize*2, 100)))
	if err != nil {
		subLog.ErrorContext(ctx, "failed to open jetstream message iterator", "err", err)
		return fmt.Errorf("nats server: open iterator %s/%s: %w", bs.stream, bs.consumer, err)
	}
	defer iter.Stop()

	stopDone := make(chan struct{})
	defer close(stopDone)
	go func() {
		select {
		case <-ctx.Done():
			iter.Stop()
		case <-stopDone:
		}
	}()

	msgCh := make(chan jetstream.Msg, s.batchSize)
	go func() {
		defer close(msgCh)
		for {
			msg, nextErr := iter.Next()
			if nextErr != nil {
				if errors.Is(nextErr, jetstream.ErrMsgIteratorClosed) || ctx.Err() != nil {
					return
				}
				if errors.Is(nextErr, jetstream.ErrNoHeartbeat) ||
					errors.Is(nextErr, jetstream.ErrConsumerLeadershipChanged) ||
					errors.Is(nextErr, nats.ErrNoResponders) {
					subLog.WarnContext(ctx, "recoverable jetstream pull error", "err", nextErr)
					continue
				}
				subLog.ErrorContext(ctx, "terminal jetstream pull error", "err", nextErr)
				return
			}
			select {
			case msgCh <- msg:
			case <-ctx.Done():
				_ = msg.Nak()
				return
			}
		}
	}()

	batch := make([]jetstream.Msg, 0, s.batchSize)
	ticker := time.NewTicker(s.flushInterval)
	defer ticker.Stop()

	for {
		select {
		case msg, ok := <-msgCh:
			if !ok {
				if len(batch) == 0 {
					return nil
				}
				tailCtx, tailCancel := s.newTailContext()
				defer tailCancel()
				if err := s.flushBatch(tailCtx, subLog, bs, batch, true); err != nil {
					return fmt.Errorf("nats server: tail flush %s/%s: %w", bs.stream, bs.consumer, err)
				}
				return nil
			}
			batch = append(batch, msg)
			if len(batch) >= s.batchSize {
				failed := s.flushBatch(ctx, subLog, bs, batch, false) != nil
				batch = batch[:0]
				if failed && !sleepContext(ctx, s.retryBackoff) {
					return nil
				}
			}

		case <-ticker.C:
			if len(batch) == 0 {
				continue
			}
			failed := s.flushBatch(ctx, subLog, bs, batch, false) != nil
			batch = batch[:0]
			if failed && !sleepContext(ctx, s.retryBackoff) {
				return nil
			}
		}
	}
}

func (s *Server) flushBatch(
	ctx context.Context,
	log *slog.Logger,
	bs boundSubscription,
	batch []jetstream.Msg,
	isTail bool,
) error {
	snapshot := slices.Clone(batch)
	if err := bs.handler(ctx, snapshot); err != nil {
		log.ErrorContext(ctx, "nats batch handler failed",
			"messages", len(snapshot),
			"err", err,
		)
		for _, msg := range snapshot {
			var nakErr error
			if isTail || s.retryBackoff <= 0 {
				nakErr = msg.Nak()
			} else {
				nakErr = msg.NakWithDelay(s.retryBackoff)
			}
			if nakErr != nil {
				log.WarnContext(ctx, "nats nak message failed", "err", nakErr)
			}
		}
		return err
	}

	for _, msg := range snapshot {
		if ackErr := msg.Ack(); ackErr != nil {
			log.WarnContext(ctx, "nats ack message failed", "err", ackErr)
		}
	}
	return nil
}

func (s *Server) newTailContext() (context.Context, context.CancelFunc) {
	s.mu.Lock()
	base := s.stopCtx
	s.mu.Unlock()
	if base == nil {
		base = context.Background()
	}
	if _, hasDeadline := base.Deadline(); hasDeadline {
		return base, func() {}
	}
	return context.WithTimeout(base, s.stopTimeout)
}

func (s *Server) closeConn() {
	s.closeOnce.Do(func() {
		if s.conn.IsClosed() {
			return
		}
		if err := s.conn.Drain(); err != nil {
			s.conn.Close()
			return
		}
		timer := time.NewTimer(infranats.DefaultDrainTimeout)
		defer timer.Stop()
		select {
		case <-s.closedCh:
		case <-timer.C:
			s.log.Warn("nats server: timed out waiting for connection drain")
			s.conn.Close()
		}
	})
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

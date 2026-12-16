// Package nats 将 servora.infra.nats.v1.NATS 配置转换为官方 nats.go 连接与现代 JetStream 客户端。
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
	svrtls "github.com/Servora-Kit/servora/security/tls"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"
)

const (
	// DefaultTimeout 为建连与 JetStream 管理请求的默认超时时间。
	DefaultTimeout = 5 * time.Second
	// DefaultDrainTimeout 限制关闭前等待异步发布确认与连接 Drain 的最长时长。
	DefaultDrainTimeout = 5 * time.Second
	// DefaultPublishAsyncMaxPending 限制异步发布未确认消息的最大积压量，防止断联时内存失控。
	DefaultPublishAsyncMaxPending = 4096
)

// BuildOptions 克隆并校验 cfg，将其映射为原生 []nats.Option 并追加 extra。
func BuildOptions(cfg *natspb.NATS, extra ...nats.Option) ([]nats.Option, error) {
	if cfg == nil {
		return nil, errors.New("nats: config must not be nil")
	}
	cloned := proto.Clone(cfg).(*natspb.NATS)
	if err := cloned.Apply(); err != nil {
		return nil, fmt.Errorf("nats: config: %w", err)
	}

	if len(cloned.GetUrls()) == 0 {
		return nil, errors.New("nats: urls must not be empty")
	}
	for i, rawURL := range cloned.GetUrls() {
		if strings.TrimSpace(rawURL) == "" {
			return nil, fmt.Errorf("nats: urls[%d] must not be empty", i)
		}
	}

	timeout := DefaultTimeout
	if d := cloned.GetTimeout(); d != nil && d.AsDuration() > 0 {
		timeout = d.AsDuration()
	}

	opts := make([]nats.Option, 0, 4+len(extra))
	opts = append(opts, nats.Timeout(timeout), nats.DrainTimeout(DefaultDrainTimeout))
	if name := strings.TrimSpace(cloned.GetName()); name != "" {
		opts = append(opts, nats.Name(name))
	}

	tlsCfg, err := svrtls.BuildClientTLS(cloned.GetTls())
	if err != nil {
		return nil, fmt.Errorf("nats: build TLS config: %w", err)
	}
	if tlsCfg != nil {
		opts = append(opts, nats.Secure(tlsCfg))
	}

	if auth := cloned.GetAuth(); auth != nil {
		authOpt, authErr := buildAuthOption(auth)
		if authErr != nil {
			return nil, authErr
		}
		if authOpt != nil {
			opts = append(opts, authOpt)
		}
	}

	opts = append(opts, extra...)
	return opts, nil
}

// New 根据 cfg 建立必填的 NATS 连接与 JetStream 句柄，返回带异步发布排空与 Drain 的 cleanup。
// 调用方如需 Core NATS 连接，直接通过 js.Conn() 获取。
func New(cfg *natspb.NATS, l *slog.Logger) (jetstream.JetStream, func(), error) {
	log := l
	if log == nil {
		log = slog.Default()
	}

	var closeOnce sync.Once
	closedCh := make(chan struct{})
	extraOpts := append(connLogOptions(log), nats.ClosedHandler(func(*nats.Conn) {
		closeOnce.Do(func() { close(closedCh) })
	}))

	opts, err := BuildOptions(cfg, extraOpts...)
	if err != nil {
		return nil, nil, err
	}

	nc, err := nats.Connect(strings.Join(cfg.GetUrls(), ","), opts...)
	if err != nil {
		return nil, nil, fmt.Errorf("nats: connect: %w", err)
	}

	timeout := DefaultTimeout
	if d := cfg.GetTimeout(); d != nil && d.AsDuration() > 0 {
		timeout = d.AsDuration()
	}

	js, err := jetstream.New(
		nc,
		jetstream.WithDefaultTimeout(timeout),
		jetstream.WithPublishAsyncMaxPending(DefaultPublishAsyncMaxPending),
		jetstream.WithPublishAsyncErrHandler(func(_ jetstream.JetStream, msg *nats.Msg, pubErr error) {
			var subject, msgID string
			if msg != nil {
				subject = msg.Subject
				if msg.Header != nil {
					msgID = msg.Header.Get(jetstream.MsgIDHeader)
				}
			}
			log.Error("nats: async jetstream publish failed",
				slog.String("subject", subject),
				slog.String("msg_id", msgID),
				slog.String("err", pubErr.Error()),
			)
		}),
	)
	if err != nil {
		nc.Close()
		return nil, nil, fmt.Errorf("nats: create jetstream: %w", err)
	}

	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			flushCtx, cancel := context.WithTimeout(context.Background(), DefaultDrainTimeout)
			defer cancel()
			select {
			case <-js.PublishAsyncComplete():
			case <-flushCtx.Done():
				log.Warn("nats: timed out waiting for async publish acks",
					slog.Int("pending", js.PublishAsyncPending()),
				)
			}
			if nc.IsClosed() {
				return
			}
			if drainErr := nc.Drain(); drainErr != nil {
				log.Warn("nats: drain connection failed", slog.String("err", drainErr.Error()))
				nc.Close()
				return
			}
			select {
			case <-closedCh:
			case <-flushCtx.Done():
				log.Warn("nats: timed out waiting for connection drain")
				nc.Close()
			}
		})
	}

	return js, cleanup, nil
}

// NewOptional 为可选 NATS / JetStream 客户端构造器（面向 DI 直接注入）：
//   - cfg 为 nil 或 urls 全为空白：返回 (nil, func() {}, nil)
//   - 配置非法或连通失败：返回 (nil, nil, err)
//   - 连接成功：返回 (js, cleanup, nil)
func NewOptional(cfg *natspb.NATS, l *slog.Logger) (jetstream.JetStream, func(), error) {
	if cfg == nil || !slices.ContainsFunc(cfg.GetUrls(), func(s string) bool { return strings.TrimSpace(s) != "" }) {
		return nil, func() {}, nil
	}
	return New(cfg, l)
}

func buildAuthOption(auth *natspb.NATS_Auth) (nats.Option, error) {
	token := strings.TrimSpace(auth.GetToken())
	user := strings.TrimSpace(auth.GetUsername())
	pass := auth.GetPassword()
	creds := strings.TrimSpace(auth.GetCredentialsFile())

	hasUserPass := user != "" || pass != ""
	if hasUserPass && (user == "" || pass == "") {
		return nil, errors.New("nats: auth.username and auth.password must be set together")
	}

	var count int
	var opt nats.Option
	if token != "" {
		count++
		opt = nats.Token(token)
	}
	if hasUserPass {
		count++
		opt = nats.UserInfo(user, pass)
	}
	if creds != "" {
		count++
		opt = nats.UserCredentials(creds)
	}
	if count > 1 {
		return nil, errors.New("nats: auth options (token, username/password, credentials_file) are mutually exclusive")
	}
	return opt, nil
}

func connLogOptions(log *slog.Logger) []nats.Option {
	return []nats.Option{
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			if err != nil {
				log.Warn("nats: disconnected", slog.String("err", err.Error()))
			}
		}),
		nats.ReconnectHandler(func(nc *nats.Conn) {
			log.Info("nats: reconnected", slog.String("url", nc.ConnectedUrl()))
		}),
		nats.ErrorHandler(func(_ *nats.Conn, sub *nats.Subscription, err error) {
			attrs := []any{slog.String("err", err.Error())}
			if sub != nil {
				attrs = append(attrs, slog.String("subject", sub.Subject))
			}
			log.Error("nats: async connection error", attrs...)
		}),
	}
}

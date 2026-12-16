// Package kafka provides platform-level franz-go client construction from
// Servora Kafka configuration.
package kafka

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	kafkapb "github.com/Servora-Kit/servora/api/go/servora/infra/kafka/v1"
	svrtls "github.com/Servora-Kit/servora/security/tls"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"
	"github.com/twmb/franz-go/plugin/kotel"
	"google.golang.org/protobuf/proto"
)

const (
	// DefaultMaxBufferedRecords bounds async producer memory when Kafka is unavailable.
	DefaultMaxBufferedRecords = 4096
	// DefaultRecordDeliveryTimeout bounds total async delivery/retry time per record.
	DefaultRecordDeliveryTimeout = 10 * time.Second
	// DefaultCloseFlushTimeout bounds how long Wire cleanup waits for in-flight records to flush.
	DefaultCloseFlushTimeout = 5 * time.Second
)

// BuildOptions clones cfg, applies proto defaults/validation, maps Kafka config
// into franz-go options, and appends caller-supplied options.
func BuildOptions(cfg *kafkapb.Kafka, extra ...kgo.Opt) ([]kgo.Opt, error) {
	if cfg == nil {
		return nil, fmt.Errorf("kafka: config must not be nil")
	}
	config := proto.Clone(cfg).(*kafkapb.Kafka)
	if err := config.Apply(); err != nil {
		return nil, err
	}
	for i, broker := range config.GetBrokers() {
		if strings.TrimSpace(broker) == "" {
			return nil, fmt.Errorf("kafka: brokers[%d] must not be empty", i)
		}
	}

	deliveryTimeout := DefaultRecordDeliveryTimeout
	if d := config.GetWriteTimeout(); d != nil && d.AsDuration() > 0 {
		deliveryTimeout = d.AsDuration()
	}

	opts := []kgo.Opt{
		kgo.SeedBrokers(config.GetBrokers()...),
		kgo.MaxBufferedRecords(DefaultMaxBufferedRecords),
		kgo.RecordDeliveryTimeout(deliveryTimeout),
	}
	if config.GetClientId() != "" {
		opts = append(opts, kgo.ClientID(config.GetClientId()))
	}

	if d := config.GetDialTimeout(); d != nil && d.AsDuration() > 0 {
		opts = append(opts, kgo.DialTimeout(d.AsDuration()))
	}
	if d := config.GetReadTimeout(); d != nil && d.AsDuration() > 0 {
		opts = append(opts, kgo.RetryTimeout(d.AsDuration()))
	}
	if d := config.GetWriteTimeout(); d != nil && d.AsDuration() > 0 {
		opts = append(opts, kgo.ProduceRequestTimeout(d.AsDuration()))
	}
	if d := config.GetRetryBackoff(); d != nil && d.AsDuration() > 0 {
		backoff := d.AsDuration()
		opts = append(opts, kgo.RetryBackoffFn(func(int) time.Duration { return backoff }))
	}
	if config.GetRetryMax() > 0 {
		retries := int(config.GetRetryMax())
		opts = append(opts,
			kgo.RequestRetries(retries),
			kgo.RecordRetries(retries),
			kgo.UnknownTopicRetries(retries),
		)
	}

	switch config.GetRequiredAcks() {
	case kafkapb.RequiredAcks_REQUIRED_ACKS_NONE:
		opts = append(opts, kgo.RequiredAcks(kgo.NoAck()), kgo.DisableIdempotentWrite())
	case kafkapb.RequiredAcks_REQUIRED_ACKS_LEADER:
		opts = append(opts, kgo.RequiredAcks(kgo.LeaderAck()), kgo.DisableIdempotentWrite())
	case kafkapb.RequiredAcks_REQUIRED_ACKS_ALL:
		opts = append(opts, kgo.RequiredAcks(kgo.AllISRAcks()))
	}

	switch config.GetCompression() {
	case kafkapb.Compression_COMPRESSION_NONE:
		opts = append(opts, kgo.ProducerBatchCompression(kgo.NoCompression()))
	case kafkapb.Compression_COMPRESSION_GZIP:
		opts = append(opts, kgo.ProducerBatchCompression(kgo.GzipCompression()))
	case kafkapb.Compression_COMPRESSION_SNAPPY:
		opts = append(opts, kgo.ProducerBatchCompression(kgo.SnappyCompression()))
	case kafkapb.Compression_COMPRESSION_LZ4:
		opts = append(opts, kgo.ProducerBatchCompression(kgo.Lz4Compression()))
	case kafkapb.Compression_COMPRESSION_ZSTD:
		opts = append(opts, kgo.ProducerBatchCompression(kgo.ZstdCompression()))
	}

	tlsCfg, err := svrtls.BuildClientTLS(config.GetTls())
	if err != nil {
		return nil, fmt.Errorf("kafka: build TLS config: %w", err)
	}
	if tlsCfg != nil {
		opts = append(opts, kgo.DialTLSConfig(tlsCfg))
	}
	if sasl := config.GetSasl(); sasl != nil {
		auth := scram.Auth{
			User: sasl.GetUsername(),
			Pass: sasl.GetPassword(),
		}
		switch sasl.GetMechanism() {
		case kafkapb.Kafka_SASL_MECHANISM_PLAIN:
			opts = append(opts, kgo.SASL(plain.Auth{
				User: sasl.GetUsername(),
				Pass: sasl.GetPassword(),
			}.AsMechanism()))
		case kafkapb.Kafka_SASL_MECHANISM_SCRAM_SHA_256:
			opts = append(opts, kgo.SASL(auth.AsSha256Mechanism()))
		case kafkapb.Kafka_SASL_MECHANISM_SCRAM_SHA_512:
			opts = append(opts, kgo.SASL(auth.AsSha512Mechanism()))
		}
	}

	kotelSvc := kotel.NewKotel(kotel.WithTracer(kotel.NewTracer()), kotel.WithMeter(kotel.NewMeter()))
	opts = append(opts, kgo.WithHooks(kotelSvc.Hooks()...))
	opts = append(opts, extra...)
	return opts, nil
}

// New constructs a required franz-go client from Kafka config, validates
// connectivity via Ping, and returns a cleanup function that flushes buffered
// records with a bounded timeout before closing.
func New(cfg *kafkapb.Kafka, l *slog.Logger) (*kgo.Client, func(), error) {
	opts, err := BuildOptions(cfg, WithSlogLogger(l))
	if err != nil {
		return nil, nil, err
	}
	client, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, nil, fmt.Errorf("kafka: create client: %w", err)
	}

	pingCtx := context.Background()
	var cancel context.CancelFunc
	if d := cfg.GetDialTimeout(); d != nil && d.AsDuration() > 0 {
		pingCtx, cancel = context.WithTimeout(pingCtx, d.AsDuration())
		defer cancel()
	}
	if err := client.Ping(pingCtx); err != nil {
		client.Close()
		return nil, nil, fmt.Errorf("kafka: ping: %w", err)
	}

	cleanup := func() {
		flushCtx, flushCancel := context.WithTimeout(context.Background(), DefaultCloseFlushTimeout)
		defer flushCancel()
		if flushErr := client.Flush(flushCtx); flushErr != nil && l != nil {
			l.Warn("kafka: flush buffered records before close failed", "err", flushErr)
		}
		client.Close()
	}
	return client, cleanup, nil
}

// NewOptional opens an optional franz-go client for DI injection.
//
// Return semantics:
//   - (nil, noop, nil) — Kafka is not configured (cfg nil or brokers all blank).
//   - (nil, nil, err)  — configured but validation, client construction, or Ping failed.
//   - (client, cleanup, nil) — connected successfully; caller invokes cleanup on shutdown.
func NewOptional(cfg *kafkapb.Kafka, l *slog.Logger) (*kgo.Client, func(), error) {
	if cfg == nil || !slices.ContainsFunc(cfg.GetBrokers(), func(s string) bool { return strings.TrimSpace(s) != "" }) {
		return nil, func() {}, nil
	}
	return New(cfg, l)
}

// WithSlogLogger adapts a slog logger to franz-go's native logger option.
// A nil logger produces a no-op option and does not bind a global logger.
func WithSlogLogger(l *slog.Logger) kgo.Opt {
	if l == nil {
		return kgo.WithHooks()
	}
	return kgo.WithLogger(slogAdapter{log: l})
}

type slogAdapter struct {
	log *slog.Logger
}

func (a slogAdapter) Level() kgo.LogLevel {
	return kgo.LogLevelInfo
}

func (a slogAdapter) Log(level kgo.LogLevel, msg string, keyvals ...any) {
	switch level {
	case kgo.LogLevelDebug:
		a.log.Debug(msg, keyvals...)
	case kgo.LogLevelInfo:
		a.log.Info(msg, keyvals...)
	case kgo.LogLevelWarn:
		a.log.Warn(msg, keyvals...)
	case kgo.LogLevelError:
		a.log.Error(msg, keyvals...)
	}
}

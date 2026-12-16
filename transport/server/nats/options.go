package nats

import (
	"context"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	defaultBatchSize     = 100
	defaultFlushInterval = time.Second
	defaultRetryBackoff  = 500 * time.Millisecond
	defaultStopTimeout   = 10 * time.Second
)

// BatchHandler 处理单个订阅聚批拉取的 JetStream 消息切片。
// 返回 nil 时 Server 对批内全部消息执行 Ack()；返回非 nil 错误时执行 NakWithDelay(retryBackoff)。
type BatchHandler func(ctx context.Context, msgs []jetstream.Msg) error

// Subscription 描述单个 JetStream Durable Pull 订阅绑定。
type Subscription struct {
	Stream         string
	Consumer       string
	FilterSubject  string
	FilterSubjects []string
	// StreamConfig 非 nil 时，启动期检查 Stream，仅在 ErrStreamNotFound 时执行 CreateStream（不覆写既有流配置）；
	// StreamConfig 为 nil 时，要求 Stream 已由运维预建，缺失则立即失败。
	StreamConfig *jetstream.StreamConfig
	// ConsumerConfig 可选补充 AckWait / MaxDeliver / MaxAckPending 等；
	// Server 始终强制 Durable = Consumer、Name = Consumer、AckPolicy = AckExplicitPolicy。
	ConsumerConfig *jetstream.ConsumerConfig
	Handler        BatchHandler
}

// ServerOption 配置 NATS JetStream 批消费服务端。
type ServerOption func(*serverOptions)

type serverOptions struct {
	batchSize     int
	flushInterval time.Duration
	retryBackoff  time.Duration
	stopTimeout   time.Duration
	logger        *slog.Logger
	connOpts      []nats.Option
	jsOpts        []jetstream.JetStreamOpt
	subscriptions []Subscription
}

// WithSubscription 注册一个 JetStream Durable Pull 订阅与批处理回调。
func WithSubscription(sub Subscription) ServerOption {
	return func(o *serverOptions) {
		o.subscriptions = append(o.subscriptions, sub)
	}
}

// WithBatchSize 设置单批立即刷盘的消息条数阈值。
func WithBatchSize(size int) ServerOption {
	return func(o *serverOptions) {
		o.batchSize = size
	}
}

// WithFlushInterval 设置未满批时的定时刷盘间隔。
func WithFlushInterval(d time.Duration) ServerOption {
	return func(o *serverOptions) {
		o.flushInterval = d
	}
}

// WithRetryBackoff 设置 BatchHandler 失败后 NakWithDelay 重投延迟与本地拉取退避时长。
func WithRetryBackoff(d time.Duration) ServerOption {
	return func(o *serverOptions) {
		o.retryBackoff = d
	}
}

// WithStopTimeout 设置 Stop 未携带截止时间时冲刷尾批的独立超时上限。
func WithStopTimeout(d time.Duration) ServerOption {
	return func(o *serverOptions) {
		o.stopTimeout = d
	}
}

// WithLogger 绑定结构化日志记录器。
func WithLogger(l *slog.Logger) ServerOption {
	return func(o *serverOptions) {
		o.logger = l
	}
}

// WithConnOptions 追加额外的原生 nats.Option。
func WithConnOptions(opts ...nats.Option) ServerOption {
	return func(o *serverOptions) {
		o.connOpts = append(o.connOpts, opts...)
	}
}

// WithJetStreamOptions 追加额外的原生 jetstream.JetStreamOpt。
func WithJetStreamOptions(opts ...jetstream.JetStreamOpt) ServerOption {
	return func(o *serverOptions) {
		o.jsOpts = append(o.jsOpts, opts...)
	}
}

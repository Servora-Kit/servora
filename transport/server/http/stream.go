package http

import (
	"context"
	stdhttp "net/http"
	"time"

	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/grpc/metadata"
)

// TODO: (https://github.com/go-kratos/kratos/pull/3912): 待上游合入客户端断连修复并通过 RegisterOnShutdown 补齐 HTTP 长流优雅停机取消后，
// 移除 streamSignalKey、newServerStreamFilter 与 StreamContext 过渡垫片（SSEKeepAlive 属于 SSE 静默握手与保活通用辅助，按需保留），详见仓库根目录 TODO.md。

type streamSignalKey struct{}

type streamSignals struct {
	reqCtx  context.Context
	stopCtx context.Context
}

func newServerStreamFilter() (khttp.FilterFunc, func()) {
	stopCtx, cancelStreams := context.WithCancel(context.Background())
	filter := func(next stdhttp.Handler) stdhttp.Handler {
		return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
			reqCtx := r.Context()
			sig := streamSignals{reqCtx: reqCtx, stopCtx: stopCtx}
			next.ServeHTTP(w, r.WithContext(context.WithValue(reqCtx, streamSignalKey{}, sig)))
		})
	}
	return filter, cancelStreams
}

// StreamContext 为被 Kratos HTTP 流（SSE / WebSocket）经 context.WithoutCancel 剥离了取消信号的上下文
// 重新绑定两类生命周期通知，同时保留中间件注入的认证、追踪等键值且不受一元请求超时限制：
//  1. 底层 HTTP 客户端连接断开；
//  2. http.Server.Shutdown 启动时通过 RegisterOnShutdown 触发的服务端停机通知（不中断正在排空的普通短请求）。
//
// 对于本身已携带取消信号的上下文（如 gRPC 服务端流或单测上下文），直接返回派生可取消上下文。
func StreamContext(ctx context.Context) (context.Context, context.CancelFunc) {
	sig, ok := ctx.Value(streamSignalKey{}).(streamSignals)
	if !ok || ctx.Done() != nil {
		return context.WithCancel(ctx)
	}
	streamCtx, cancel := context.WithCancelCause(ctx)
	var stopReq, stopSrv func() bool
	if sig.reqCtx != nil && sig.reqCtx.Done() != nil {
		stopReq = context.AfterFunc(sig.reqCtx, func() {
			cancel(context.Cause(sig.reqCtx))
		})
	}
	if sig.stopCtx != nil && sig.stopCtx.Done() != nil {
		stopSrv = context.AfterFunc(sig.stopCtx, func() {
			cancel(context.Canceled)
		})
	}
	return streamCtx, func() {
		if stopReq != nil {
			stopReq()
		}
		if stopSrv != nil {
			stopSrv()
		}
		cancel(context.Canceled)
	}
}

// HeaderStream 抽象支持提前发送响应头的服务端流（兼容生成的 gRPC 与 Kratos HTTP ServerStream）。
type HeaderStream interface {
	SendHeader(metadata.MD) error
}

var sseKeepAliveFrame = []byte(": keep-alive\n\n")

// SSEKeepAlive 为长生命周期 HTTP SSE 流提供幂等的首包静默握手刷新与周期注释帧保活；
// 在非 HTTP 流（如原生 gRPC 流或单元测试桩）上下文中自动退化为空操作。
// Ping 应在流主协程内串行调用，不可与 stream.Send 并发执行。
type SSEKeepAlive struct {
	stream    HeaderStream
	writer    stdhttp.ResponseWriter
	interval  time.Duration
	lastFlush time.Time
}

// NewSSEKeepAlive 从服务端流上下文构造 SSE 握手与保活辅助器。interval <= 0 时默认使用 1 分钟。
func NewSSEKeepAlive(ctx context.Context, stream HeaderStream, interval time.Duration) *SSEKeepAlive {
	if interval <= 0 {
		interval = time.Minute
	}
	var writer stdhttp.ResponseWriter
	if stream != nil {
		writer, _ = khttp.ResponseWriterFromServerContext(ctx)
	}
	return &SSEKeepAlive{
		stream:   stream,
		writer:   writer,
		interval: interval,
	}
}

// Ping 在首次调用时立即刷新 SSE 200 响应头并写出保活注释帧以完成静默建连握手；
// 后续仅在距离上次刷新达到 interval 时才再次写出保活注释帧。
func (k *SSEKeepAlive) Ping() error {
	if k.writer == nil {
		return nil
	}
	if !k.lastFlush.IsZero() && time.Since(k.lastFlush) < k.interval {
		return nil
	}
	if k.lastFlush.IsZero() {
		if err := k.stream.SendHeader(nil); err != nil {
			return err
		}
	}
	if _, err := k.writer.Write(sseKeepAliveFrame); err != nil {
		return err
	}
	k.lastFlush = time.Now()
	return stdhttp.NewResponseController(k.writer).Flush()
}

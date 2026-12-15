package http

import (
	"context"
	stdhttp "net/http"
)

// TODO: (https://github.com/go-kratos/kratos/pull/3912): 待上游合入发版并升级 Kratos 后移除本过渡文件，详见仓库根目录 TODO.md。

type requestContextKey struct{}

func requestDisconnectFilter(next stdhttp.Handler) stdhttp.Handler {
	return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		reqCtx := r.Context()
		next.ServeHTTP(w, r.WithContext(context.WithValue(reqCtx, requestContextKey{}, reqCtx)))
	})
}

// StreamContext 为被 Kratos HTTP 流（SSE / WebSocket）经 context.WithoutCancel 剥离了取消信号的上下文
// 重新绑定底层 HTTP 连接断开通知，同时保留中间件注入的认证、追踪等键值且不受一元请求超时限制。
// 对于本身已携带取消信号的上下文（如 gRPC 服务端流或单测上下文），直接返回派生可取消上下文。
func StreamContext(ctx context.Context) (context.Context, context.CancelFunc) {
	reqCtx, ok := ctx.Value(requestContextKey{}).(context.Context)
	if !ok || reqCtx.Done() == nil || ctx.Done() != nil {
		return context.WithCancel(ctx)
	}
	streamCtx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(reqCtx, func() {
		cancel(context.Cause(reqCtx))
	})
	return streamCtx, func() {
		stop()
		cancel(context.Canceled)
	}
}

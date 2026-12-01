// Package transport 提供服务端与客户端共享的标准中间件链装配能力。
package transport

import (
	"log/slog"

	corev1 "github.com/Servora-Kit/servora/api/gen/go/servora/core/v1"
	"github.com/Servora-Kit/servora/obs/metrics"
	obstracing "github.com/Servora-Kit/servora/obs/tracing"
	"github.com/go-kratos/kratos/contrib/middleware/validate/v3"
	kmetrics "github.com/go-kratos/kratos/contrib/otel/v3/metrics"
	"github.com/go-kratos/kratos/contrib/otel/v3/tracing"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/middleware/circuitbreaker"
	"github.com/go-kratos/kratos/v3/middleware/logging"
	"github.com/go-kratos/kratos/v3/middleware/ratelimit"
	"github.com/go-kratos/kratos/v3/middleware/recovery"
)

// ServerMiddleware 组装标准服务端中间件链，并在固定前缀之后追加 extra 中间件。
// 固定顺序：Recovery -> [Tracing] -> Logging -> [RateLimit] -> ProtoValidate -> [Metrics] -> extra...
func ServerMiddleware(
	obs *corev1.Observability,
	m *metrics.Metrics,
	l *slog.Logger,
	rateLimit bool,
	extra ...middleware.Middleware,
) []middleware.Middleware {
	ms := make([]middleware.Middleware, 0, 6+len(extra))
	ms = append(ms, recovery.Recovery())
	if obstracing.Enabled(obs) {
		ms = append(ms, tracing.Server())
	}
	ms = append(ms, logging.Server(l))
	if rateLimit {
		ms = append(ms, ratelimit.Server())
	}
	ms = append(ms, validate.ProtoValidate())
	if m != nil {
		ms = append(ms, kmetrics.Server(
			kmetrics.WithSeconds(m.ServerSeconds),
			kmetrics.WithRequests(m.ServerRequests),
		))
	}
	for _, mw := range extra {
		if mw != nil {
			ms = append(ms, mw)
		}
	}
	return ms
}

// ClientMiddleware 组装标准客户端中间件链，并在固定前缀之后追加 extra 中间件。
// 固定顺序：Recovery -> [Tracing] -> Logging -> [CircuitBreaker] -> [Metrics] -> extra...
func ClientMiddleware(
	obs *corev1.Observability,
	m *metrics.Metrics,
	l *slog.Logger,
	circuitBreaker bool,
	extra ...middleware.Middleware,
) []middleware.Middleware {
	ms := make([]middleware.Middleware, 0, 5+len(extra))
	ms = append(ms, recovery.Recovery())
	if obstracing.Enabled(obs) {
		ms = append(ms, tracing.Client())
	}
	ms = append(ms, logging.Client(l))
	if circuitBreaker {
		ms = append(ms, circuitbreaker.Client())
	}
	if m != nil {
		ms = append(ms, kmetrics.Client(
			kmetrics.WithSeconds(m.ClientSeconds),
			kmetrics.WithRequests(m.ClientRequests),
		))
	}
	for _, mw := range extra {
		if mw != nil {
			ms = append(ms, mw)
		}
	}
	return ms
}

package http

import (
	"log/slog"
	"slices"

	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	corsv1 "github.com/Servora-Kit/servora/api/go/servora/transport/http/cors/v1"
	serverv1 "github.com/Servora-Kit/servora/api/go/servora/transport/server/v1"
	"github.com/Servora-Kit/servora/obs/metrics"
	"github.com/Servora-Kit/servora/transport/server/http/health"
	"github.com/go-kratos/kratos/v3/middleware"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

type Registrar func(*khttp.Server)

type ServerOption func(*serverOptions)

type serverOptions struct {
	conf             *serverv1.Server_HTTP
	obs              *obsv1.Observability
	metrics          *metrics.Metrics
	logger           *slog.Logger
	disableRateLimit bool
	middleware       []middleware.Middleware
	filters          []khttp.FilterFunc
	cors             *corsv1.CORS
	registrars       []Registrar
	healthHandler    *health.Handler
	apiDocsData      []byte
}

func WithConfig(c *serverv1.Server_HTTP) ServerOption {
	return func(o *serverOptions) {
		o.conf = c
	}
}

func WithObservability(obs *obsv1.Observability, m *metrics.Metrics, l *slog.Logger) ServerOption {
	return func(o *serverOptions) {
		o.obs = obs
		o.metrics = m
		o.logger = l
	}
}

func WithoutRateLimit() ServerOption {
	return func(o *serverOptions) {
		o.disableRateLimit = true
	}
}

func WithMiddleware(mw ...middleware.Middleware) ServerOption {
	return func(o *serverOptions) {
		o.middleware = slices.Clone(mw)
	}
}

// WithFilter 按声明顺序安装原生 HTTP 中间件，首个位于最外层；启用的内置 CORS 位于自定义 Filter 之外。
func WithFilter(filters ...khttp.FilterFunc) ServerOption {
	return func(o *serverOptions) {
		o.filters = append(o.filters, filters...)
	}
}

func WithCORS(c *corsv1.CORS) ServerOption {
	return func(o *serverOptions) {
		o.cors = c
	}
}

func WithServices(registrars ...Registrar) ServerOption {
	return func(o *serverOptions) {
		o.registrars = slices.Clone(registrars)
	}
}

// WithHealthCheck 启用健康探针端点，自动注册 GET /healthz 与 GET /readyz。
func WithHealthCheck(h *health.Handler) ServerOption {
	return func(o *serverOptions) {
		o.healthHandler = h
	}
}

// WithAPIDocsData 提供默认内嵌的 OpenAPI 文档字节（通常来自 //go:embed）。
// 仅当 server.http.api_docs.enable 为 true 且配置未显式声明 documents 或非默认 path 时生效；
// 若配置显式指定了 documents 或自定义 path，优先使用配置来源。
func WithAPIDocsData(data []byte) ServerOption {
	return func(o *serverOptions) {
		o.apiDocsData = slices.Clone(data)
	}
}

package grpc

import (
	"log/slog"
	"slices"

	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	serverv1 "github.com/Servora-Kit/servora/api/go/servora/transport/server/v1"
	"github.com/Servora-Kit/servora/obs/metrics"
	"github.com/go-kratos/kratos/v3/middleware"
	kgrpc "github.com/go-kratos/kratos/v3/transport/grpc"
)

type Registrar func(*kgrpc.Server)

type ServerOption func(*serverOptions)

type serverOptions struct {
	conf             *serverv1.Server_GRPC
	obs              *obsv1.Observability
	metrics          *metrics.Metrics
	logger           *slog.Logger
	disableRateLimit bool
	middleware       []middleware.Middleware
	registrars       []Registrar
}

func WithConfig(c *serverv1.Server_GRPC) ServerOption {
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

func WithServices(registrars ...Registrar) ServerOption {
	return func(o *serverOptions) {
		o.registrars = slices.Clone(registrars)
	}
}

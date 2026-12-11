package logger

import (
	"context"
	"log/slog"

	bootstrapv1 "github.com/Servora-Kit/servora/api/go/servora/bootstrap/v1"
	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	"github.com/Servora-Kit/servora/obs/internal/otelutil"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	sdklog "go.opentelemetry.io/otel/sdk/log"
)

const otelScopeName = "github.com/Servora-Kit/servora/obs/logger"

func buildOtelHandler(transport otelutil.Transport, app *bootstrapv1.App, lvl slog.Level) (slog.Handler, func(context.Context) error, error) {
	exp, err := newOtelExporter(context.Background(), transport)
	if err != nil {
		return nil, nil, err
	}

	lp := sdklog.NewLoggerProvider(
		sdklog.WithResource(otelutil.NewResource(app)),
		sdklog.WithProcessor(sdklog.NewBatchProcessor(exp)),
	)

	h := &levelFilterHandler{
		next:     otelslog.NewHandler(otelScopeName, otelslog.WithLoggerProvider(lp)),
		minLevel: lvl,
	}
	closer := func(ctx context.Context) error {
		shutdownCtx, cancel := otelutil.WithShutdownTimeout(ctx, otelutil.DefaultShutdownTimeout)
		defer cancel()
		return lp.Shutdown(shutdownCtx)
	}
	return h, closer, nil
}

func newOtelExporter(ctx context.Context, transport otelutil.Transport) (sdklog.Exporter, error) {
	switch transport.Protocol {
	case obsv1.OtlpProtocol_OTLP_PROTOCOL_HTTP_PROTOBUF:
		opts := otelutil.BuildHTTPOptions(transport, otelutil.HTTPBuilders[otlploghttp.Option]{
			Endpoint:    otlploghttp.WithEndpoint,
			EndpointURL: otlploghttp.WithEndpointURL,
			Insecure:    otlploghttp.WithInsecure,
			TLS:         otlploghttp.WithTLSClientConfig,
			Headers:     otlploghttp.WithHeaders,
			Timeout:     otlploghttp.WithTimeout,
		})
		return otlploghttp.New(ctx, opts...)
	default:
		opts := otelutil.BuildGRPCOptions(transport, otelutil.GRPCBuilders[otlploggrpc.Option]{
			Endpoint:    otlploggrpc.WithEndpoint,
			EndpointURL: otlploggrpc.WithEndpointURL,
			Insecure:    otlploggrpc.WithInsecure,
			TLS:         otlploggrpc.WithTLSCredentials,
			Headers:     otlploggrpc.WithHeaders,
			Timeout:     otlploggrpc.WithTimeout,
		})
		return otlploggrpc.New(ctx, opts...)
	}
}

type levelFilterHandler struct {
	next     slog.Handler
	minLevel slog.Level
}

func (h *levelFilterHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.minLevel && h.next.Enabled(ctx, level)
}

func (h *levelFilterHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level < h.minLevel {
		return nil
	}
	return h.next.Handle(ctx, r)
}

func (h *levelFilterHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &levelFilterHandler{next: h.next.WithAttrs(attrs), minLevel: h.minLevel}
}

func (h *levelFilterHandler) WithGroup(name string) slog.Handler {
	return &levelFilterHandler{next: h.next.WithGroup(name), minLevel: h.minLevel}
}

package tracing

import (
	"context"
	"fmt"
	"strings"

	bootstrapv1 "github.com/Servora-Kit/servora/api/go/servora/bootstrap/v1"
	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	"github.com/Servora-Kit/servora/obs/internal/otelutil"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	tracesdk "go.opentelemetry.io/otel/sdk/trace"
)

const (
	defaultProdSamplingRatio = 0.1
	defaultDevSamplingRatio  = 1.0
)

// Enabled 报告可观测性配置是否启用了链路追踪。
func Enabled(obs *obsv1.Observability) bool {
	return obs.GetTrace().GetEnable()
}

// New 根据 Observability 与 App 配置初始化 OpenTelemetry Trace Provider，
// 返回接收上下文的关闭函数；未启用时返回 noop closer。
func New(obs *obsv1.Observability, app *bootstrapv1.App) (func(context.Context) error, error) {
	if obs != nil {
		if err := obs.Apply(); err != nil {
			return nil, fmt.Errorf("trace: config: %w", err)
		}
	}
	if !Enabled(obs) {
		return func(context.Context) error { return nil }, nil
	}

	c := obs.GetTrace()
	merged := otelutil.MergeOtlp(obs.GetOtlp(), c.GetOtlp())
	transport, err := otelutil.ResolveTransport(merged)
	if err != nil {
		return nil, fmt.Errorf("trace: %w", err)
	}

	exporter, err := newSpanExporter(context.Background(), transport)
	if err != nil {
		return nil, fmt.Errorf("trace: exporter: %w", err)
	}

	samplingRatio := resolveSamplingRatio(c.SamplingRatio, app.GetEnv())
	tp := tracesdk.NewTracerProvider(
		tracesdk.WithSampler(tracesdk.ParentBased(tracesdk.TraceIDRatioBased(samplingRatio))),
		tracesdk.WithBatcher(exporter),
		tracesdk.WithResource(otelutil.NewResource(app)),
	)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(
		propagation.NewCompositeTextMapPropagator(
			propagation.TraceContext{},
			propagation.Baggage{},
		),
	)

	closer := func(ctx context.Context) error {
		shutdownCtx, cancel := otelutil.WithShutdownTimeout(ctx, otelutil.DefaultShutdownTimeout)
		defer cancel()
		return tp.Shutdown(shutdownCtx)
	}

	return closer, nil
}

func resolveSamplingRatio(ratio *float64, env string) float64 {
	if ratio != nil {
		return *ratio
	}
	switch strings.ToLower(strings.TrimSpace(env)) {
	case "dev", "development", "local", "test":
		return defaultDevSamplingRatio
	default:
		return defaultProdSamplingRatio
	}
}

func newSpanExporter(ctx context.Context, transport otelutil.Transport) (*otlptrace.Exporter, error) {
	switch transport.Protocol {
	case obsv1.OtlpProtocol_OTLP_PROTOCOL_HTTP_PROTOBUF:
		opts := otelutil.BuildHTTPOptions(transport, otelutil.HTTPBuilders[otlptracehttp.Option]{
			Endpoint:    otlptracehttp.WithEndpoint,
			EndpointURL: otlptracehttp.WithEndpointURL,
			Insecure:    otlptracehttp.WithInsecure,
			TLS:         otlptracehttp.WithTLSClientConfig,
			Headers:     otlptracehttp.WithHeaders,
			Timeout:     otlptracehttp.WithTimeout,
		})
		return otlptracehttp.New(ctx, opts...)
	default:
		opts := otelutil.BuildGRPCOptions(transport, otelutil.GRPCBuilders[otlptracegrpc.Option]{
			Endpoint:    otlptracegrpc.WithEndpoint,
			EndpointURL: otlptracegrpc.WithEndpointURL,
			Insecure:    otlptracegrpc.WithInsecure,
			TLS:         otlptracegrpc.WithTLSCredentials,
			Headers:     otlptracegrpc.WithHeaders,
			Timeout:     otlptracegrpc.WithTimeout,
		})
		return otlptracegrpc.New(ctx, opts...)
	}
}

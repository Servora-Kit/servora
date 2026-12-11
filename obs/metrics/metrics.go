package metrics

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"

	bootstrapv1 "github.com/Servora-Kit/servora/api/go/servora/bootstrap/v1"
	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	"github.com/Servora-Kit/servora/obs/internal/otelutil"
	kratosmetrics "github.com/go-kratos/kratos/contrib/otel/v3/metrics"
	promclient "github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	otelruntime "go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

const (
	meterName             = "github.com/Servora-Kit/servora/obs/metrics"
	histogramBucketSuffix = "_bucket"
)

type Metrics struct {
	ServerRequests metric.Int64Counter
	ServerSeconds  metric.Float64Histogram
	ClientRequests metric.Int64Counter
	ClientSeconds  metric.Float64Histogram
	Handler        http.Handler

	provider *sdkmetric.MeterProvider
	close    sync.Once
	closeErr error
}

// New 根据 Observability 与 App 配置初始化指标运行时，支持 Prometheus Pull 与 OTLP Push 独立开关或共存。
// 未启用任何导出方式时返回 (nil, noop, nil)。
func New(obs *obsv1.Observability, app *bootstrapv1.App) (*Metrics, func(context.Context) error, error) {
	if obs != nil {
		if err := obs.Apply(); err != nil {
			return nil, nil, fmt.Errorf("metrics: config: %w", err)
		}
	}

	c := obs.GetMetrics()
	promEnabled := c.GetPrometheus().GetEnable()
	otlpCfg := c.GetOtlp()
	otlpEnabled := otlpCfg.GetEnable()
	if !promEnabled && !otlpEnabled {
		return nil, func(context.Context) error { return nil }, nil
	}

	// Validate OTLP transport before creating any exporters/readers.
	var otlpTransport otelutil.Transport
	if otlpEnabled {
		var err error
		merged := otelutil.MergeOtlp(obs.GetOtlp(), otlpCfg.GetOtlp())
		otlpTransport, err = otelutil.ResolveTransport(merged)
		if err != nil {
			return nil, nil, fmt.Errorf("metrics: otlp: %w", err)
		}
	}

	var (
		readers []sdkmetric.Reader
		handler http.Handler
	)

	if promEnabled {
		reg := promclient.NewRegistry()
		reg.MustRegister(
			collectors.NewGoCollector(),
			collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		)
		promExp, err := otelprom.New(otelprom.WithRegisterer(reg))
		if err != nil {
			return nil, nil, fmt.Errorf("metrics: prometheus exporter: %w", err)
		}
		readers = append(readers, promExp)
		handler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	}

	if otlpEnabled {
		exp, err := newOTLPExporter(context.Background(), otlpTransport)
		if err != nil {
			return nil, nil, fmt.Errorf("metrics: otlp exporter: %w", err)
		}
		var periodicOpts []sdkmetric.PeriodicReaderOption
		if interval := otlpCfg.GetExportInterval(); interval != nil {
			periodicOpts = append(periodicOpts, sdkmetric.WithInterval(interval.AsDuration()))
		}
		readers = append(readers, sdkmetric.NewPeriodicReader(exp, periodicOpts...))
	}

	providerOpts := []sdkmetric.Option{
		sdkmetric.WithResource(otelutil.NewResource(app)),
		sdkmetric.WithView(
			kratosmetrics.DefaultSecondsHistogramView(histogramInstrumentName(kratosmetrics.DefaultServerSecondsHistogramName)),
			kratosmetrics.DefaultSecondsHistogramView(histogramInstrumentName(kratosmetrics.DefaultClientSecondsHistogramName)),
		),
	}
	for _, r := range readers {
		providerOpts = append(providerOpts, sdkmetric.WithReader(r))
	}

	provider := sdkmetric.NewMeterProvider(providerOpts...)
	otel.SetMeterProvider(provider)

	if otlpEnabled && !otlpCfg.GetDisableRuntimeMetrics() {
		if err := otelruntime.Start(otelruntime.WithMeterProvider(provider)); err != nil {
			_ = provider.Shutdown(context.Background())
			return nil, nil, fmt.Errorf("metrics: runtime instrumentation: %w", err)
		}
	}

	meter := provider.Meter(meterName)

	serverRequests, err := kratosmetrics.DefaultRequestsCounter(meter, kratosmetrics.DefaultServerRequestsCounterName)
	if err != nil {
		_ = provider.Shutdown(context.Background())
		return nil, nil, err
	}

	serverSeconds, err := kratosmetrics.DefaultSecondsHistogram(meter, histogramInstrumentName(kratosmetrics.DefaultServerSecondsHistogramName))
	if err != nil {
		_ = provider.Shutdown(context.Background())
		return nil, nil, err
	}

	clientRequests, err := kratosmetrics.DefaultRequestsCounter(meter, kratosmetrics.DefaultClientRequestsCounterName)
	if err != nil {
		_ = provider.Shutdown(context.Background())
		return nil, nil, err
	}

	clientSeconds, err := kratosmetrics.DefaultSecondsHistogram(meter, histogramInstrumentName(kratosmetrics.DefaultClientSecondsHistogramName))
	if err != nil {
		_ = provider.Shutdown(context.Background())
		return nil, nil, err
	}

	m := &Metrics{
		ServerRequests: serverRequests,
		ServerSeconds:  serverSeconds,
		ClientRequests: clientRequests,
		ClientSeconds:  clientSeconds,
		Handler:        handler,
		provider:       provider,
	}

	return m, m.Close, nil
}

func (m *Metrics) Meter(name string, opts ...metric.MeterOption) metric.Meter {
	if m == nil || m.provider == nil {
		return noop.NewMeterProvider().Meter(name, opts...)
	}
	return m.provider.Meter(name, opts...)
}

func (m *Metrics) Close(ctx context.Context) error {
	if m == nil || m.provider == nil {
		return nil
	}
	m.close.Do(func() {
		shutdownCtx, cancel := otelutil.WithShutdownTimeout(ctx, otelutil.DefaultShutdownTimeout)
		defer cancel()
		m.closeErr = m.provider.Shutdown(shutdownCtx)
	})
	return m.closeErr
}

func newOTLPExporter(ctx context.Context, transport otelutil.Transport) (sdkmetric.Exporter, error) {
	switch transport.Protocol {
	case obsv1.OtlpProtocol_OTLP_PROTOCOL_HTTP_PROTOBUF:
		opts := otelutil.BuildHTTPOptions(transport, otelutil.HTTPBuilders[otlpmetrichttp.Option]{
			Endpoint:    otlpmetrichttp.WithEndpoint,
			EndpointURL: otlpmetrichttp.WithEndpointURL,
			Insecure:    otlpmetrichttp.WithInsecure,
			TLS:         otlpmetrichttp.WithTLSClientConfig,
			Headers:     otlpmetrichttp.WithHeaders,
			Timeout:     otlpmetrichttp.WithTimeout,
		})
		return otlpmetrichttp.New(ctx, opts...)
	default:
		opts := otelutil.BuildGRPCOptions(transport, otelutil.GRPCBuilders[otlpmetricgrpc.Option]{
			Endpoint:    otlpmetricgrpc.WithEndpoint,
			EndpointURL: otlpmetricgrpc.WithEndpointURL,
			Insecure:    otlpmetricgrpc.WithInsecure,
			TLS:         otlpmetricgrpc.WithTLSCredentials,
			Headers:     otlpmetricgrpc.WithHeaders,
			Timeout:     otlpmetricgrpc.WithTimeout,
		})
		return otlpmetricgrpc.New(ctx, opts...)
	}
}

func histogramInstrumentName(name string) string {
	return strings.TrimSuffix(name, histogramBucketSuffix)
}

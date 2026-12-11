package metrics

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	bootstrapv1 "github.com/Servora-Kit/servora/api/go/servora/bootstrap/v1"
	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	promclient "github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
)

func promOnlyObs() *obsv1.Observability {
	return &obsv1.Observability{
		Metrics: &obsv1.Metrics{
			Prometheus: &obsv1.Metrics_Prometheus{Enable: true},
		},
	}
}

func TestNew_Disabled(t *testing.T) {
	m, cleanup, err := New(nil, &bootstrapv1.App{Name: "disabled"})
	if err != nil {
		t.Fatalf("New disabled error = %v", err)
	}
	if m != nil {
		t.Fatalf("New disabled metrics = %#v, want nil", m)
	}
	if cleanup == nil {
		t.Fatal("New disabled cleanup is nil")
	}
	if err := cleanup(context.Background()); err != nil {
		t.Fatalf("noop cleanup error = %v", err)
	}
}

func TestNew_HandlerExposesRuntimeAndCustomMetrics(t *testing.T) {
	restoreMeterProvider(t)

	m, cleanup, err := New(
		promOnlyObs(),
		&bootstrapv1.App{Name: "metrics-test", Env: "test", Version: "v0.0.0"},
	)
	if err != nil {
		t.Fatalf("New enabled error = %v", err)
	}
	t.Cleanup(func() { _ = cleanup(context.Background()) })
	if m == nil || m.Handler == nil {
		t.Fatal("New enabled metrics or handler is nil")
	}

	meter := m.Meter("github.com/Servora-Kit/servora/obs/metrics/test")
	counter, err := meter.Int64Counter("servora_custom_events")
	if err != nil {
		t.Fatalf("create custom counter: %v", err)
	}
	counter.Add(context.Background(), 3)

	body := scrape(t, m.Handler)
	assertContains(t, body, "servora_custom_events")
	assertContains(t, body, "go_goroutines")
	assertContains(t, body, "target_info")
	assertContains(t, body, `service_name="metrics-test"`)
}

func TestNew_HandlerExposesServerAndClientInstruments(t *testing.T) {
	restoreMeterProvider(t)

	m, cleanup, err := New(promOnlyObs(), &bootstrapv1.App{Name: "instrument-test"})
	if err != nil {
		t.Fatalf("New enabled error = %v", err)
	}
	t.Cleanup(func() { _ = cleanup(context.Background()) })

	ctx := context.Background()
	m.ServerRequests.Add(ctx, 1)
	m.ServerSeconds.Record(ctx, 0.01)
	m.ClientRequests.Add(ctx, 1)
	m.ClientSeconds.Record(ctx, 0.02)

	body := scrape(t, m.Handler)
	assertContains(t, body, "server_requests_code_total")
	assertContains(t, body, "server_requests_seconds_bucket")
	assertContains(t, body, "client_requests_code_total")
	assertContains(t, body, "client_requests_seconds_bucket")
	if strings.Contains(body, "requests_seconds_bucket_bucket") {
		t.Fatalf("histogram name has duplicate bucket suffix:\n%s", body)
	}
}

func TestNew_GlobalMeterProviderExportsThroughHandler(t *testing.T) {
	restoreMeterProvider(t)

	m, cleanup, err := New(promOnlyObs(), &bootstrapv1.App{Name: "global-provider-test"})
	if err != nil {
		t.Fatalf("New enabled error = %v", err)
	}
	t.Cleanup(func() { _ = cleanup(context.Background()) })

	counter, err := otel.Meter("github.com/example/thirdparty").Int64Counter("servora_global_provider_events")
	if err != nil {
		t.Fatalf("create global-provider counter: %v", err)
	}
	counter.Add(context.Background(), 1)

	body := scrape(t, m.Handler)
	assertContains(t, body, "servora_global_provider_events")
}

func TestNew_DefaultPrometheusRegistryDoesNotLeak(t *testing.T) {
	restoreMeterProvider(t)

	name := uniqueMetricName(t, "servora_default_registry_leak")
	c := promclient.NewCounter(promclient.CounterOpts{
		Name: name,
		Help: "metric registered only on the Prometheus default registry",
	})
	if err := promclient.DefaultRegisterer.Register(c); err != nil {
		t.Fatalf("register default metric: %v", err)
	}
	t.Cleanup(func() {
		promclient.DefaultRegisterer.Unregister(c)
	})
	c.Inc()

	m, cleanup, err := New(promOnlyObs(), &bootstrapv1.App{Name: "registry-test"})
	if err != nil {
		t.Fatalf("New enabled error = %v", err)
	}
	t.Cleanup(func() { _ = cleanup(context.Background()) })

	body := scrape(t, m.Handler)
	if strings.Contains(body, name) {
		t.Fatalf("Servora metrics handler leaked default registry metric %q:\n%s", name, body)
	}
}

func TestNew_OTLPHTTPAndPrometheusCoexistWithRuntimeMetrics(t *testing.T) {
	restoreMeterProvider(t)

	var (
		mu       sync.Mutex
		gotAuth  string
		gotPath  string
		gotBatch *colmetricspb.ExportMetricsServiceRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := &colmetricspb.ExportMetricsServiceRequest{}
		_ = proto.Unmarshal(body, req)
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotBatch = req
		mu.Unlock()
		resp, _ := proto.Marshal(&colmetricspb.ExportMetricsServiceResponse{})
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(resp)
	}))
	defer srv.Close()

	m, cleanup, err := New(
		&obsv1.Observability{
			Otlp: &obsv1.Otlp{
				Endpoint: srv.URL + "/api/default/v1/metrics",
				Protocol: obsv1.OtlpProtocol_OTLP_PROTOCOL_HTTP_PROTOBUF,
				Headers:  map[string]string{"Authorization": "Basic bWV0cmljczp0ZXN0"},
			},
			Metrics: &obsv1.Metrics{
				Prometheus: &obsv1.Metrics_Prometheus{Enable: true},
				Otlp: &obsv1.Metrics_OtlpExport{
					Enable:         true,
					ExportInterval: durationpb.New(time.Minute),
				},
			},
		},
		&bootstrapv1.App{Name: "iam.service", Version: "v1.0.0", Env: "dev"},
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if m.Handler == nil {
		t.Fatal("expected Prometheus handler when both Prometheus and OTLP enabled")
	}

	m.ServerRequests.Add(context.Background(), 2)
	body := scrape(t, m.Handler)
	assertContains(t, body, "server_requests_code_total")

	if err := cleanup(context.Background()); err != nil {
		t.Fatalf("cleanup() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotAuth != "Basic bWV0cmljczp0ZXN0" || gotPath != "/api/default/v1/metrics" {
		t.Fatalf("auth=%q path=%q, want Basic bWV0cmljczp0ZXN0 / /api/default/v1/metrics", gotAuth, gotPath)
	}
	if gotBatch == nil || len(gotBatch.GetResourceMetrics()) == 0 {
		t.Fatal("expected exported metrics batch on shutdown flush")
	}
	rm := gotBatch.GetResourceMetrics()[0]
	attrs := map[string]string{}
	for _, kv := range rm.GetResource().GetAttributes() {
		attrs[kv.GetKey()] = kv.GetValue().GetStringValue()
	}
	if attrs["service.name"] != "iam.service" || attrs["service.version"] != "v1.0.0" || attrs["deployment.environment.name"] != "dev" {
		t.Fatalf("unexpected metrics resource attrs: %#v", attrs)
	}
	var hasServerReq, hasGoRuntime bool
	for _, sm := range rm.GetScopeMetrics() {
		for _, metric := range sm.GetMetrics() {
			if metric.GetName() == "server_requests_code_total" {
				hasServerReq = true
			}
			if strings.HasPrefix(metric.GetName(), "go.") {
				hasGoRuntime = true
			}
		}
	}
	if !hasServerReq || !hasGoRuntime {
		t.Fatalf("exported metrics missing expected series: hasServerReq=%t hasGoRuntime=%t", hasServerReq, hasGoRuntime)
	}
}

type captureMetricsServer struct {
	colmetricspb.UnimplementedMetricsServiceServer
	mu   sync.Mutex
	auth string
	org  string
}

func (s *captureMetricsServer) Export(ctx context.Context, _ *colmetricspb.ExportMetricsServiceRequest) (*colmetricspb.ExportMetricsServiceResponse, error) {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		s.mu.Lock()
		if vals := md.Get("authorization"); len(vals) > 0 {
			s.auth = vals[0]
		}
		if vals := md.Get("organization"); len(vals) > 0 {
			s.org = vals[0]
		}
		s.mu.Unlock()
	}
	return &colmetricspb.ExportMetricsServiceResponse{}, nil
}

func TestNew_OTLPGRPCOnlyHasNilHandlerAndSendsHeaders(t *testing.T) {
	restoreMeterProvider(t)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	capture := &captureMetricsServer{}
	colmetricspb.RegisterMetricsServiceServer(gs, capture)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	m, cleanup, err := New(
		&obsv1.Observability{
			Otlp: &obsv1.Otlp{
				Endpoint: lis.Addr().String(),
				Insecure: true,
				Headers: map[string]string{
					"Authorization": "Basic Z3JwYzptZXRyaWNz",
					"organization":  "default",
				},
			},
			Metrics: &obsv1.Metrics{
				Otlp: &obsv1.Metrics_OtlpExport{
					Enable:                true,
					DisableRuntimeMetrics: true,
				},
			},
		},
		&bootstrapv1.App{Name: "otlp-only.service", Env: "test"},
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if m.Handler != nil {
		t.Fatal("expected nil Prometheus Handler when prometheus is disabled")
	}

	m.ServerRequests.Add(context.Background(), 1)
	if err := cleanup(context.Background()); err != nil {
		t.Fatalf("cleanup() error = %v", err)
	}

	capture.mu.Lock()
	defer capture.mu.Unlock()
	if capture.auth != "Basic Z3JwYzptZXRyaWNz" || capture.org != "default" {
		t.Fatalf("grpc metadata auth=%q org=%q", capture.auth, capture.org)
	}
}

func TestNew_RejectsInvalidOTLPConfig(t *testing.T) {
	_, _, err := New(
		&obsv1.Observability{
			Metrics: &obsv1.Metrics{
				Otlp: &obsv1.Metrics_OtlpExport{Enable: true},
			},
		},
		&bootstrapv1.App{Name: "bad-metrics"},
	)
	if err == nil {
		t.Fatal("expected error when metrics.otlp enabled without endpoint")
	}
}

func TestMetrics_CloseIsIdempotent(t *testing.T) {
	restoreMeterProvider(t)

	m, _, err := New(promOnlyObs(), &bootstrapv1.App{Name: "close-test"})
	if err != nil {
		t.Fatalf("New enabled error = %v", err)
	}

	if err := m.Close(context.Background()); err != nil {
		t.Fatalf("first Close error = %v", err)
	}
	if err := m.Close(context.Background()); err != nil {
		t.Fatalf("second Close error = %v", err)
	}
}

func TestMetrics_NilMeterIsNoop(t *testing.T) {
	var m *Metrics
	if meter := m.Meter("github.com/Servora-Kit/servora/obs/metrics/test"); meter == nil {
		t.Fatal("nil Metrics returned nil Meter")
	}
}

func scrape(t *testing.T, h http.Handler) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status = %d, body:\n%s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func assertContains(t *testing.T, body, want string) {
	t.Helper()
	if !strings.Contains(body, want) {
		t.Fatalf("metrics output missing %q:\n%s", want, body)
	}
}

func restoreMeterProvider(t *testing.T) {
	t.Helper()
	prev := otel.GetMeterProvider()
	t.Cleanup(func() {
		otel.SetMeterProvider(prev)
	})
}

func uniqueMetricName(t *testing.T, prefix string) string {
	t.Helper()
	replacer := strings.NewReplacer("/", "_", "-", "_", " ", "_")
	return replacer.Replace(prefix+"_"+t.Name()) + "_" + strconv.FormatInt(time.Now().UnixNano(), 10)
}

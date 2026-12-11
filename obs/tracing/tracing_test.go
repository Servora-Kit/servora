package tracing

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	bootstrapv1 "github.com/Servora-Kit/servora/api/go/servora/bootstrap/v1"
	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
	"go.opentelemetry.io/otel"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

func TestResolveSamplingRatio(t *testing.T) {
	tests := []struct {
		name  string
		ratio *float64
		env   string
		want  float64
	}{
		{name: "dev default", env: "dev", want: defaultDevSamplingRatio},
		{name: "prod default", env: "prod", want: defaultProdSamplingRatio},
		{name: "explicit value", env: "prod", ratio: proto.Float64(0.25), want: 0.25},
		{name: "explicit zero overrides dev", env: "dev", ratio: proto.Float64(0), want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveSamplingRatio(tt.ratio, tt.env); got != tt.want {
				t.Fatalf("resolveSamplingRatio() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEnabledAndNoop(t *testing.T) {
	if Enabled(nil) {
		t.Fatal("Enabled(nil) = true, want false")
	}
	if Enabled(&obsv1.Observability{Otlp: &obsv1.Otlp{Endpoint: "localhost:4317", Insecure: true}}) {
		t.Fatal("Enabled without trace.enable = true, want false")
	}
	if !Enabled(&obsv1.Observability{Trace: &obsv1.Trace{Enable: true}}) {
		t.Fatal("Enabled with trace.enable = false, want true")
	}

	closer, err := New(nil, &bootstrapv1.App{Name: "noop.service", Env: "dev"})
	if err != nil {
		t.Fatalf("New(nil) error = %v", err)
	}
	if err := closer(context.Background()); err != nil {
		t.Fatalf("noop closer error = %v", err)
	}
}

func TestNew_RejectsInvalidConfig(t *testing.T) {
	cases := []struct {
		name string
		obs  *obsv1.Observability
	}{
		{
			name: "invalid sampling ratio negative",
			obs:  &obsv1.Observability{Trace: &obsv1.Trace{Enable: true, SamplingRatio: proto.Float64(-0.1)}},
		},
		{
			name: "invalid sampling ratio above one",
			obs:  &obsv1.Observability{Trace: &obsv1.Trace{Enable: true, SamplingRatio: proto.Float64(1.1)}},
		},
		{
			name: "enabled without endpoint",
			obs:  &obsv1.Observability{Trace: &obsv1.Trace{Enable: true}},
		},
		{
			name: "conflicting insecure and tls",
			obs: &obsv1.Observability{
				Trace: &obsv1.Trace{
					Enable: true,
					Otlp:   &obsv1.Otlp{Endpoint: "otel:4317", Insecure: true, Tls: &tlspb.TLS{Enable: true}},
				},
			},
		},
		{
			name: "empty header key",
			obs: &obsv1.Observability{
				Otlp:  &obsv1.Otlp{Endpoint: "otel:4317", Insecure: true, Headers: map[string]string{"": "secret"}},
				Trace: &obsv1.Trace{Enable: true},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if closer, err := New(tc.obs, &bootstrapv1.App{Name: "svc", Env: "dev"}); err == nil || closer != nil {
				t.Fatalf("%s: closer=%t err=%v, want error", tc.name, closer != nil, err)
			}
		})
	}
}

func TestNew_HTTPExportsInheritingSharedOtlpWithHeadersAndResource(t *testing.T) {
	restoreTracerProvider(t)

	var (
		mu       sync.Mutex
		gotAuth  string
		gotPath  string
		gotBatch *coltracepb.ExportTraceServiceRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := &coltracepb.ExportTraceServiceRequest{}
		_ = proto.Unmarshal(body, req)
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotBatch = req
		mu.Unlock()
		resp, _ := proto.Marshal(&coltracepb.ExportTraceServiceResponse{})
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(resp)
	}))
	defer srv.Close()

	closer, err := New(
		&obsv1.Observability{
			Otlp: &obsv1.Otlp{
				Endpoint: srv.URL + "/api/default/v1/traces",
				Protocol: obsv1.OtlpProtocol_OTLP_PROTOCOL_HTTP_PROTOBUF,
				Headers:  map[string]string{"Authorization": "Basic dGVzdDp0ZXN0"},
			},
			Trace: &obsv1.Trace{
				Enable:        true,
				SamplingRatio: proto.Float64(1.0),
			},
		},
		&bootstrapv1.App{Name: "iam.service", Version: "v1.0.0", Env: "dev"},
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	_, span := otel.Tracer("test").Start(context.Background(), "ping")
	span.End()

	if err := closer(context.Background()); err != nil {
		t.Fatalf("closer() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotAuth != "Basic dGVzdDp0ZXN0" {
		t.Fatalf("Authorization header = %q, want Basic dGVzdDp0ZXN0", gotAuth)
	}
	if gotPath != "/api/default/v1/traces" {
		t.Fatalf("path = %q, want /api/default/v1/traces", gotPath)
	}
	if gotBatch == nil || len(gotBatch.GetResourceSpans()) == 0 {
		t.Fatal("expected exported trace batch")
	}
	attrs := map[string]string{}
	for _, kv := range gotBatch.GetResourceSpans()[0].GetResource().GetAttributes() {
		attrs[kv.GetKey()] = kv.GetValue().GetStringValue()
	}
	if attrs["service.name"] != "iam.service" || attrs["service.version"] != "v1.0.0" || attrs["deployment.environment.name"] != "dev" {
		t.Fatalf("unexpected resource attrs: %#v", attrs)
	}
}

type captureTraceServer struct {
	coltracepb.UnimplementedTraceServiceServer
	mu   sync.Mutex
	auth string
	org  string
}

func (s *captureTraceServer) Export(ctx context.Context, _ *coltracepb.ExportTraceServiceRequest) (*coltracepb.ExportTraceServiceResponse, error) {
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
	return &coltracepb.ExportTraceServiceResponse{}, nil
}

func TestNew_GRPCExportsWithOverrideHeaders(t *testing.T) {
	restoreTracerProvider(t)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	capture := &captureTraceServer{}
	coltracepb.RegisterTraceServiceServer(gs, capture)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	closer, err := New(
		&obsv1.Observability{
			Otlp: &obsv1.Otlp{
				Endpoint: lis.Addr().String(),
				Insecure: true,
				Headers:  map[string]string{"organization": "default"},
			},
			Trace: &obsv1.Trace{
				Enable:        true,
				SamplingRatio: proto.Float64(1.0),
				Otlp: &obsv1.Otlp{
					Headers: map[string]string{"Authorization": "Basic Z3JwYzp0ZXN0"},
				},
			},
		},
		&bootstrapv1.App{Name: "grpc.service", Version: "v2.0.0", Env: "test"},
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	_, span := otel.Tracer("test").Start(context.Background(), "grpc-op")
	span.End()

	if err := closer(context.Background()); err != nil {
		t.Fatalf("closer() error = %v", err)
	}

	capture.mu.Lock()
	defer capture.mu.Unlock()
	if capture.auth != "Basic Z3JwYzp0ZXN0" {
		t.Fatalf("grpc authorization metadata = %q, want Basic Z3JwYzp0ZXN0", capture.auth)
	}
	if capture.org != "default" {
		t.Fatalf("grpc organization metadata = %q, want default", capture.org)
	}
}

func restoreTracerProvider(t *testing.T) {
	t.Helper()
	prev := otel.GetTracerProvider()
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
	})
}

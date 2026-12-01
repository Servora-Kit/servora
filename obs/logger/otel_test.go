package logger

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	corev1 "github.com/Servora-Kit/servora/api/gen/go/servora/core/v1"
	tlspb "github.com/Servora-Kit/servora/api/gen/go/servora/security/tls/v1"
	"go.opentelemetry.io/contrib/bridges/otelslog"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

type mockExporter struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (e *mockExporter) Export(_ context.Context, records []sdklog.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.records = append(e.records, records...)
	return nil
}

func (e *mockExporter) Shutdown(context.Context) error   { return nil }
func (e *mockExporter) ForceFlush(context.Context) error { return nil }

func TestOtelHandler_TraceCorrelation(t *testing.T) {
	exp := &mockExporter{}
	lp := sdklog.NewLoggerProvider(
		sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)),
	)
	t.Cleanup(func() { _ = lp.Shutdown(context.Background()) })

	h := otelslog.NewHandler("test", otelslog.WithLoggerProvider(lp))
	l := slog.New(h)

	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	ctx, span := tp.Tracer("test").Start(context.Background(), "op")
	defer span.End()

	l.InfoContext(ctx, "with-trace", "key", "val")

	_ = lp.ForceFlush(context.Background())

	exp.mu.Lock()
	defer exp.mu.Unlock()

	if len(exp.records) == 0 {
		t.Fatal("expected at least one log record")
	}

	r := exp.records[0]
	sc := trace.SpanContextFromContext(ctx)
	if r.TraceID() != sc.TraceID() {
		t.Errorf("trace_id mismatch: got %s, want %s", r.TraceID(), sc.TraceID())
	}
	if r.SpanID() != sc.SpanID() {
		t.Errorf("span_id mismatch: got %s, want %s", r.SpanID(), sc.SpanID())
	}
}

func TestOtelHandler_NoSpan_NoTrace(t *testing.T) {
	exp := &mockExporter{}
	lp := sdklog.NewLoggerProvider(
		sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)),
	)
	t.Cleanup(func() { _ = lp.Shutdown(context.Background()) })

	h := otelslog.NewHandler("test", otelslog.WithLoggerProvider(lp))
	slog.New(h).Info("no-trace")

	_ = lp.ForceFlush(context.Background())

	exp.mu.Lock()
	defer exp.mu.Unlock()

	if len(exp.records) == 0 {
		t.Fatal("expected record")
	}
	if exp.records[0].TraceID().IsValid() {
		t.Error("expected invalid trace_id when no span in ctx")
	}
}

func TestStdoutHandler_InjectsTraceAndSpanID(t *testing.T) {
	var buf bytes.Buffer
	l, closer, err := New(
		&corev1.Bootstrap{
			App: &corev1.App{Name: "iam.service", Env: "dev"},
			Obs: &corev1.Observability{Log: &corev1.Log{
				Backends: []*corev1.Log_LogBackend{{
					Backend: &corev1.Log_LogBackend_Stdout{Stdout: &corev1.Log_StdoutBackend{}},
				}},
			}},
		},
		WithLogHandlerFunc(func(_ io.Writer, lvl slog.Level) slog.Handler {
			return slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: lvl})
		}),
	)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = closer(context.Background()) }()

	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	ctx, span := tp.Tracer("test").Start(context.Background(), "op")
	defer span.End()

	l.With("service", "iam.service").InfoContext(ctx, "hello-trace")

	sc := trace.SpanContextFromContext(ctx)
	out := buf.String()
	if !strings.Contains(out, sc.TraceID().String()) || !strings.Contains(out, sc.SpanID().String()) {
		t.Fatalf("stdout log missing trace/span IDs (%s / %s): %s", sc.TraceID(), sc.SpanID(), out)
	}
}

func TestLevelFilterHandler_PreservesLevelAcrossWithAndGroup(t *testing.T) {
	exp := &mockExporter{}
	lp := sdklog.NewLoggerProvider(
		sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)),
	)
	t.Cleanup(func() { _ = lp.Shutdown(context.Background()) })

	base := &levelFilterHandler{
		next:     otelslog.NewHandler(otelScopeName, otelslog.WithLoggerProvider(lp)),
		minLevel: slog.LevelWarn,
	}
	l := slog.New(base).With("service", "iam.service").WithGroup("req")

	l.Debug("drop-debug")
	l.Info("drop-info")
	l.Warn("keep-warn")
	l.Error("keep-error")

	_ = lp.ForceFlush(context.Background())

	exp.mu.Lock()
	defer exp.mu.Unlock()
	if len(exp.records) != 2 {
		t.Fatalf("exported record count = %d, want 2 (warn + error)", len(exp.records))
	}
	if got := exp.records[0].Body().AsString(); got != "keep-warn" {
		t.Fatalf("first record body = %q, want keep-warn", got)
	}
	if got := exp.records[1].Body().AsString(); got != "keep-error" {
		t.Fatalf("second record body = %q, want keep-error", got)
	}
}

func TestNew_OtelHTTPBackendInheritsSharedOtlpAndMergesHeaders(t *testing.T) {
	var (
		mu        sync.Mutex
		gotAuth   string
		gotStream string
		gotPath   string
		gotBatch  *collogspb.ExportLogsServiceRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := &collogspb.ExportLogsServiceRequest{}
		_ = proto.Unmarshal(body, req)
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotStream = r.Header.Get("stream-name")
		gotPath = r.URL.Path
		gotBatch = req
		mu.Unlock()
		resp, _ := proto.Marshal(&collogspb.ExportLogsServiceResponse{})
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(resp)
	}))
	defer srv.Close()

	l, closer, err := New(&corev1.Bootstrap{
		App: &corev1.App{Name: "iam.service", Version: "v1.2.3", Env: "dev"},
		Obs: &corev1.Observability{
			Otlp: &corev1.Otlp{
				Endpoint: srv.URL + "/api/default/v1/logs",
				Protocol: corev1.OtlpProtocol_OTLP_PROTOCOL_HTTP_PROTOBUF,
				Headers:  map[string]string{"Authorization": "Basic dGVzdDp0ZXN0"},
			},
			Log: &corev1.Log{
				Level: corev1.Log_LOG_LEVEL_INFO,
				Backends: []*corev1.Log_LogBackend{{
					Backend: &corev1.Log_LogBackend_Otel{Otel: &corev1.Log_OtelBackend{
						Otlp: &corev1.Otlp{
							Headers: map[string]string{"stream-name": "iam-logs"},
						},
					}},
				}},
			},
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	l.Debug("filtered-out")
	l.Info("visible-info")

	if err := closer(context.Background()); err != nil {
		t.Fatalf("closer() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotAuth != "Basic dGVzdDp0ZXN0" || gotStream != "iam-logs" {
		t.Fatalf("headers auth=%q stream=%q, want Basic dGVzdDp0ZXN0 / iam-logs", gotAuth, gotStream)
	}
	if gotPath != "/api/default/v1/logs" {
		t.Fatalf("path = %q, want /api/default/v1/logs", gotPath)
	}
	if gotBatch == nil || len(gotBatch.GetResourceLogs()) == 0 {
		t.Fatal("expected exported logs batch")
	}
	rl := gotBatch.GetResourceLogs()[0]
	attrs := map[string]string{}
	for _, kv := range rl.GetResource().GetAttributes() {
		attrs[kv.GetKey()] = kv.GetValue().GetStringValue()
	}
	if attrs["service.name"] != "iam.service" || attrs["service.version"] != "v1.2.3" || attrs["deployment.environment.name"] != "dev" {
		t.Fatalf("unexpected log resource attrs: %#v", attrs)
	}
	records := rl.GetScopeLogs()[0].GetLogRecords()
	if len(records) != 1 || records[0].GetBody().GetStringValue() != "visible-info" {
		t.Fatalf("unexpected exported log records: %+v", records)
	}
}

type captureLogsServer struct {
	collogspb.UnimplementedLogsServiceServer
	mu   sync.Mutex
	auth string
	org  string
}

func (s *captureLogsServer) Export(ctx context.Context, _ *collogspb.ExportLogsServiceRequest) (*collogspb.ExportLogsServiceResponse, error) {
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
	return &collogspb.ExportLogsServiceResponse{}, nil
}

func TestNew_OtelGRPCBackendInheritsSharedOtlp(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gs := grpc.NewServer()
	capture := &captureLogsServer{}
	collogspb.RegisterLogsServiceServer(gs, capture)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	l, closer, err := New(&corev1.Bootstrap{
		App: &corev1.App{Name: "audit.service", Version: "v0.1.0", Env: "test"},
		Obs: &corev1.Observability{
			Otlp: &corev1.Otlp{
				Endpoint: lis.Addr().String(),
				Insecure: true,
				Headers: map[string]string{
					"Authorization": "Basic bG9nOnRlc3Q=",
					"organization":  "default",
				},
			},
			Log: &corev1.Log{
				Level: corev1.Log_LOG_LEVEL_INFO,
				Backends: []*corev1.Log_LogBackend{{
					Backend: &corev1.Log_LogBackend_Otel{Otel: &corev1.Log_OtelBackend{}},
				}},
			},
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	l.Info("grpc-log")

	if err := closer(context.Background()); err != nil {
		t.Fatalf("closer() error = %v", err)
	}

	capture.mu.Lock()
	defer capture.mu.Unlock()
	if capture.auth != "Basic bG9nOnRlc3Q=" {
		t.Fatalf("grpc authorization = %q, want Basic bG9nOnRlc3Q=", capture.auth)
	}
	if capture.org != "default" {
		t.Fatalf("grpc organization = %q, want default", capture.org)
	}
}

func TestNew_InvalidOtelBackendRejectedBeforeOpeningFileBackend(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "app.log")
	_, closer, err := New(&corev1.Bootstrap{
		App: &corev1.App{Name: "svc", Env: "dev"},
		Obs: &corev1.Observability{Log: &corev1.Log{
			Backends: []*corev1.Log_LogBackend{
				{Backend: &corev1.Log_LogBackend_File{File: &corev1.Log_FileBackend{Path: proto.String(logPath)}}},
				{Backend: &corev1.Log_LogBackend_Otel{Otel: &corev1.Log_OtelBackend{
					Otlp: &corev1.Otlp{
						Endpoint: "otel:4317",
						Insecure: true,
						Tls:      &tlspb.TLS{Enable: true},
					},
				}}},
			},
		}},
	})
	if err == nil || closer != nil {
		t.Fatalf("expected error on conflicting otel TLS config, got closer=%t err=%v", closer != nil, err)
	}
}

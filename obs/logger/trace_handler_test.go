package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	corev1 "github.com/Servora-Kit/servora/api/gen/go/servora/core/v1"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// testSpanContext returns a context carrying a valid span and its SpanContext.
func testSpanContext(t *testing.T) (context.Context, trace.SpanContext) {
	t.Helper()
	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	ctx, span := tp.Tracer("test").Start(context.Background(), "op")
	t.Cleanup(func() { span.End() })
	return ctx, trace.SpanContextFromContext(ctx)
}

func TestTraceContextHandler_InjectionScenarios(t *testing.T) {
	ctx, sc := testSpanContext(t)

	t.Run("with span", func(t *testing.T) {
		var buf bytes.Buffer
		l := slog.New(wrapTraceContext(slog.NewTextHandler(&buf, nil)))
		l.InfoContext(ctx, "msg")
		out := buf.String()
		if !strings.Contains(out, "trace_id="+sc.TraceID().String()) || !strings.Contains(out, "span_id="+sc.SpanID().String()) {
			t.Fatalf("missing trace/span IDs in %q", out)
		}
	})

	t.Run("without span", func(t *testing.T) {
		var buf bytes.Buffer
		l := slog.New(wrapTraceContext(slog.NewTextHandler(&buf, nil)))
		l.Info("no-span")
		if out := buf.String(); strings.Contains(out, "trace_id=") || strings.Contains(out, "span_id=") {
			t.Fatalf("unexpected trace/span IDs in %q", out)
		}
	})

	t.Run("with attrs", func(t *testing.T) {
		var buf bytes.Buffer
		l := slog.New(wrapTraceContext(slog.NewTextHandler(&buf, nil))).With("service", "svc")
		l.InfoContext(ctx, "msg")
		out := buf.String()
		if !strings.Contains(out, "service=svc") || !strings.Contains(out, "trace_id="+sc.TraceID().String()) {
			t.Fatalf("attrs or trace/span IDs missing in %q", out)
		}
	})

	t.Run("with group", func(t *testing.T) {
		var buf bytes.Buffer
		l := slog.New(wrapTraceContext(slog.NewTextHandler(&buf, nil))).WithGroup("req")
		l.InfoContext(ctx, "msg")
		out := buf.String()
		if !strings.Contains(out, "trace_id="+sc.TraceID().String()) || !strings.Contains(out, "span_id="+sc.SpanID().String()) {
			t.Fatalf("trace/span IDs missing in %q", out)
		}
	})
}

func TestNew_DefaultStdoutHandler_InjectsTraceContext(t *testing.T) {
	ctx, sc := testSpanContext(t)

	f, err := os.CreateTemp(t.TempDir(), "stdout-*.log")
	if err != nil {
		t.Fatalf("create temp stdout: %v", err)
	}
	old := os.Stdout
	os.Stdout = f
	t.Cleanup(func() { os.Stdout = old })

	l, closer, err := New(&corev1.Bootstrap{
		App: &corev1.App{Name: "svc", Env: "prod"},
		Obs: &corev1.Observability{Log: &corev1.Log{
			Backends: []*corev1.Log_LogBackend{{
				Backend: &corev1.Log_LogBackend_Stdout{Stdout: &corev1.Log_StdoutBackend{Format: corev1.Log_LOG_FORMAT_JSON}},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	l.InfoContext(ctx, "with-span")
	l.InfoContext(context.Background(), "no-span")
	if err := closer(context.Background()); err != nil {
		t.Fatalf("closer() error = %v", err)
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatalf("seek temp stdout: %v", err)
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read temp stdout: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout lines = %d, want 2: %s", len(lines), raw)
	}

	var withSpan map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &withSpan); err != nil {
		t.Fatalf("unmarshal %q: %v", lines[0], err)
	}
	if withSpan["message"] != "with-span" {
		t.Fatalf("first line message = %v, want with-span", withSpan["message"])
	}
	if withSpan["trace_id"] != sc.TraceID().String() || withSpan["span_id"] != sc.SpanID().String() {
		t.Fatalf("trace/span mismatch: got %v / %v, want %s / %s", withSpan["trace_id"], withSpan["span_id"], sc.TraceID(), sc.SpanID())
	}

	var noSpan map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &noSpan); err != nil {
		t.Fatalf("unmarshal %q: %v", lines[1], err)
	}
	if noSpan["message"] != "no-span" {
		t.Fatalf("second line message = %v, want no-span", noSpan["message"])
	}
	if _, ok := noSpan["trace_id"]; ok {
		t.Fatalf("unexpected trace_id without span: %v", noSpan)
	}
	if _, ok := noSpan["span_id"]; ok {
		t.Fatalf("unexpected span_id without span: %v", noSpan)
	}
}

func TestNew_FileBackend_InjectsTraceContext(t *testing.T) {
	ctx, sc := testSpanContext(t)

	path := filepath.Join(t.TempDir(), "app.log")
	l, closer, err := New(&corev1.Bootstrap{
		App: &corev1.App{Name: "svc", Env: "prod"},
		Obs: &corev1.Observability{Log: &corev1.Log{
			Backends: []*corev1.Log_LogBackend{{
				Backend: &corev1.Log_LogBackend_File{File: &corev1.Log_FileBackend{Path: &path}},
			}},
		}},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	l.InfoContext(ctx, "file-span")
	if err := closer(context.Background()); err != nil {
		t.Fatalf("closer() error = %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(raw), &rec); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if rec["trace_id"] != sc.TraceID().String() || rec["span_id"] != sc.SpanID().String() {
		t.Fatalf("trace/span mismatch: got %v / %v, want %s / %s", rec["trace_id"], rec["span_id"], sc.TraceID(), sc.SpanID())
	}
}

func TestNew_ConcurrentRequests_TraceIsolation(t *testing.T) {
	var buf lockedBuffer
	l, closer, err := New(&corev1.Bootstrap{
		App: &corev1.App{Name: "svc", Env: "prod"},
		Obs: &corev1.Observability{Log: &corev1.Log{
			Backends: []*corev1.Log_LogBackend{{
				Backend: &corev1.Log_LogBackend_Stdout{Stdout: &corev1.Log_StdoutBackend{}},
			}},
		}},
	}, WithLogHandlerFunc(func(_ io.Writer, lvl slog.Level) slog.Handler {
		return slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: lvl})
	}))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	const requests = 16
	base := l.With("service", "svc")
	var wg sync.WaitGroup
	for range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, span := tp.Tracer("test").Start(context.Background(), "op")
			defer span.End()
			sc := trace.SpanContextFromContext(ctx)
			base.InfoContext(ctx, "concurrent", "want_trace", sc.TraceID().String(), "want_span", sc.SpanID().String())
		}()
	}
	wg.Wait()
	if err := closer(context.Background()); err != nil {
		t.Fatalf("closer() error = %v", err)
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != requests {
		t.Fatalf("log lines = %d, want %d: %s", len(lines), requests, lines)
	}
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal %q: %v", line, err)
		}
		if rec["trace_id"] != rec["want_trace"] || rec["span_id"] != rec["want_span"] {
			t.Fatalf("trace/span mismatch: got %v / %v, want %v / %v", rec["trace_id"], rec["span_id"], rec["want_trace"], rec["want_span"])
		}
		if rec["service"] != "svc" {
			t.Fatalf("service attr = %v, want svc", rec["service"])
		}
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *lockedBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *lockedBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

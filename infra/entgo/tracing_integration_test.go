package ent_test

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"testing"

	dbv1 "github.com/Servora-Kit/servora/api/go/servora/infra/db/v1"
	servoraent "github.com/Servora-Kit/servora/infra/entgo"
	_ "github.com/mattn/go-sqlite3"
	"go.opentelemetry.io/otel/trace"
)

type attrCaptureHandler struct {
	mu      sync.Mutex
	records []map[string]any
}

func (h *attrCaptureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *attrCaptureHandler) Handle(_ context.Context, r slog.Record) error {
	m := make(map[string]any, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		m[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, m)
	h.mu.Unlock()
	return nil
}

func (h *attrCaptureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *attrCaptureHandler) WithGroup(string) slog.Handler      { return h }

func TestIntegration_SqliteExecWithTrace(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	capture := &attrCaptureHandler{}
	wrapped, err := servoraent.NewDriver(
		&dbv1.Database{Dsn: "sqlite://:memory:"},
		servoraent.WithDB(db),
		servoraent.WithTracing(slog.New(capture)),
	)
	if err != nil {
		t.Fatalf("NewDriver: %v", err)
	}

	traceID, _ := trace.TraceIDFromHex("11111111111111111111111111111111")
	spanID, _ := trace.SpanIDFromHex("2222222222222222")
	ctx := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	}))

	if err := wrapped.Exec(ctx, "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT)", []any{}, nil); err != nil {
		t.Fatalf("Exec CREATE: %v", err)
	}
	if err := wrapped.Exec(ctx, "INSERT INTO users(name) VALUES(?)", []any{"alice"}, nil); err != nil {
		t.Fatalf("Exec INSERT: %v", err)
	}

	capture.mu.Lock()
	defer capture.mu.Unlock()
	if len(capture.records) < 2 {
		t.Fatalf("expected at least 2 log entries, got %d", len(capture.records))
	}
	got := capture.records[0]
	if got["trace_id"] != "11111111111111111111111111111111" {
		t.Errorf("trace_id mismatch on first log: %v", got["trace_id"])
	}
	if got["span_id"] != "2222222222222222" {
		t.Errorf("span_id mismatch on first log: %v", got["span_id"])
	}
}

package ent

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"

	"entgo.io/ent/dialect"
	_ "github.com/mattn/go-sqlite3"
	"go.opentelemetry.io/otel/trace"
)

type recordedEntry struct {
	level   slog.Level
	message string
	attrs   map[string]any
}

type recordHandler struct {
	mu      sync.Mutex
	entries []recordedEntry
}

func newRecordedLogger() (*slog.Logger, *recordHandler) {
	h := &recordHandler{}
	return slog.New(h), h
}

func (h *recordHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]any, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.entries = append(h.entries, recordedEntry{
		level:   r.Level,
		message: r.Message,
		attrs:   attrs,
	})
	h.mu.Unlock()
	return nil
}

func (h *recordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordHandler) WithGroup(string) slog.Handler      { return h }

func (h *recordHandler) all() []recordedEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]recordedEntry, len(h.entries))
	copy(out, h.entries)
	return out
}

type fakeDriver struct {
	dialect.Driver
	queryCalls int
	execCalls  int
}

func (f *fakeDriver) Query(ctx context.Context, query string, args, v any) error {
	f.queryCalls++
	return nil
}
func (f *fakeDriver) Exec(ctx context.Context, query string, args, v any) error {
	f.execCalls++
	return nil
}
func (f *fakeDriver) Close() error    { return nil }
func (f *fakeDriver) Dialect() string { return "fake" }

func TestWrapWithTracing_DelegatesQueryAndNilLogger(t *testing.T) {
	inner := &fakeDriver{}
	wrapped := wrapWithTracing(inner, nil)

	if err := wrapped.Query(context.Background(), "SELECT 1", nil, nil); err != nil {
		t.Fatalf("Query returned error: %v", err)
	}
	if inner.queryCalls != 1 {
		t.Errorf("expected 1 Query call on inner, got %d", inner.queryCalls)
	}
}

type erroringDriver struct{ fakeDriver }

func (e *erroringDriver) Query(ctx context.Context, q string, a, v any) error {
	return errors.New("boom")
}

func TestWrapWithTracing_QueryErrorLogsTraceID(t *testing.T) {
	slogger, recorded := newRecordedLogger()
	wrapped := wrapWithTracing(&erroringDriver{}, slogger)

	traceID, _ := trace.TraceIDFromHex("0c655cd077ab20bd780fa1504e4da2c9")
	spanID, _ := trace.SpanIDFromHex("c16e5b0589450eb0")
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	})
	ctx := trace.ContextWithSpanContext(context.Background(), sc)

	err := wrapped.Query(ctx, "SELECT 1", nil, nil)
	if err == nil {
		t.Fatal("expected error from inner driver")
	}

	logs := recorded.all()
	if len(logs) != 1 {
		t.Fatalf("expected 1 log entry, got %d", len(logs))
	}
	if logs[0].level != slog.LevelError {
		t.Errorf("expected Error level, got %v", logs[0].level)
	}
	got := logs[0].attrs
	if got["trace_id"] != "0c655cd077ab20bd780fa1504e4da2c9" {
		t.Errorf("trace_id mismatch: %v", got["trace_id"])
	}
	if got["span_id"] != "c16e5b0589450eb0" {
		t.Errorf("span_id mismatch: %v", got["span_id"])
	}
	if got["sql"] != "SELECT 1" {
		t.Errorf("sql mismatch: %v", got["sql"])
	}
	if got["error"] != "boom" {
		t.Errorf("error field mismatch: %v", got["error"])
	}
}

func TestWrapWithTracing_QuerySuccessDebugLog(t *testing.T) {
	slogger, recorded := newRecordedLogger()

	wrapped := wrapWithTracing(&fakeDriver{}, slogger)
	if err := wrapped.Query(context.Background(), "SELECT 1", nil, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	logs := recorded.all()
	if len(logs) != 1 {
		t.Fatalf("expected 1 log entry, got %d", len(logs))
	}
	if logs[0].level != slog.LevelDebug {
		t.Errorf("expected Debug level, got %v", logs[0].level)
	}
	if logs[0].message != "ent.query" {
		t.Errorf("expected message ent.query, got %q", logs[0].message)
	}
}

func TestWrapWithTracing_ExecMirrorsQuery(t *testing.T) {
	slogger, recorded := newRecordedLogger()
	wrapped := wrapWithTracing(&fakeDriver{}, slogger)

	if err := wrapped.Exec(context.Background(), "INSERT INTO t VALUES(?)", []any{1}, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	logs := recorded.all()
	if len(logs) != 1 {
		t.Fatalf("expected 1 log entry, got %d", len(logs))
	}
	if logs[0].message != "ent.exec" {
		t.Errorf("expected message ent.exec, got %q", logs[0].message)
	}
}

type fakeTx struct {
	queryCalls int
	committed  bool
	rolled     bool
}

func (t *fakeTx) Query(ctx context.Context, q string, a, v any) error { t.queryCalls++; return nil }
func (t *fakeTx) Exec(ctx context.Context, q string, a, v any) error  { return nil }
func (t *fakeTx) Commit() error                                       { t.committed = true; return nil }
func (t *fakeTx) Rollback() error                                     { t.rolled = true; return nil }

type txProvidingDriver struct {
	fakeDriver
	tx *fakeTx
}

func (d *txProvidingDriver) Tx(ctx context.Context) (dialect.Tx, error) {
	d.tx = &fakeTx{}
	return d.tx, nil
}

func TestWrapWithTracing_TxQueryEmitsTraceLog(t *testing.T) {
	slogger, recorded := newRecordedLogger()
	inner := &txProvidingDriver{}
	wrapped := wrapWithTracing(inner, slogger)

	traceID, _ := trace.TraceIDFromHex("aa93007433f6fed9d671232f325c08e8")
	spanID, _ := trace.SpanIDFromHex("056b6dd0acd286d2")
	ctx := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	}))

	tx, err := wrapped.Tx(ctx)
	if err != nil {
		t.Fatalf("Tx error: %v", err)
	}
	if err := tx.Query(ctx, "SELECT 2", nil, nil); err != nil {
		t.Fatalf("tx.Query error: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("tx.Commit error: %v", err)
	}

	logs := recorded.all()
	if len(logs) != 3 {
		t.Fatalf("expected 3 log entries, got %d: %+v", len(logs), logs)
	}
	queryEntry := logs[1]
	if queryEntry.attrs["trace_id"] != "aa93007433f6fed9d671232f325c08e8" {
		t.Errorf("trace_id missing or mismatch in tx.query: %v", queryEntry.attrs["trace_id"])
	}
	if inner.tx.queryCalls != 1 || !inner.tx.committed {
		t.Errorf("inner tx not exercised correctly: %+v", inner.tx)
	}
}

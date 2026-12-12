package ent

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"entgo.io/ent/dialect"
	"go.opentelemetry.io/otel/trace"
)

// tracingDriver wraps a dialect.Driver and emits slog records with OTel trace
// context for every Query/Exec/Tx call.
type tracingDriver struct {
	inner dialect.Driver
	log   *slog.Logger
}

// wrapWithTracing decorates inner with trace-correlated SQL logging.
func wrapWithTracing(inner dialect.Driver, log *slog.Logger) dialect.Driver {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &tracingDriver{inner: inner, log: log}
}

func (d *tracingDriver) Query(ctx context.Context, query string, args, v any) error {
	start := time.Now()
	err := d.inner.Query(ctx, query, args, v)
	logCallTo(d.log, ctx, "ent.query", query, time.Since(start), err)
	return err
}

// logCallTo emits a single structured log line with trace correlation.
// Shared by both tracingDriver and tracingTx.
func logCallTo(log *slog.Logger, ctx context.Context, op, sql string, elapsed time.Duration, err error) {
	attrs := make([]slog.Attr, 0, 5)
	if sql != "" {
		attrs = append(attrs, slog.String("sql", sql))
	}
	if elapsed > 0 {
		attrs = append(attrs, slog.Duration("elapsed", elapsed))
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		attrs = append(attrs,
			slog.String("trace_id", sc.TraceID().String()),
			slog.String("span_id", sc.SpanID().String()),
		)
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
		log.LogAttrs(ctx, slog.LevelError, op, attrs...)
		return
	}
	log.LogAttrs(ctx, slog.LevelDebug, op, attrs...)
}

func (d *tracingDriver) Exec(ctx context.Context, query string, args, v any) error {
	start := time.Now()
	err := d.inner.Exec(ctx, query, args, v)
	logCallTo(d.log, ctx, "ent.exec", query, time.Since(start), err)
	return err
}

func (d *tracingDriver) Tx(ctx context.Context) (dialect.Tx, error) {
	tx, err := d.inner.Tx(ctx)
	logCallTo(d.log, ctx, "ent.tx.begin", "", 0, err)
	if err != nil {
		return nil, err
	}
	return &tracingTx{inner: tx, log: d.log, ctx: ctx}, nil
}

// BeginTx retains isolation/read-only options and the transaction tracing lifecycle.
func (d *tracingDriver) BeginTx(ctx context.Context, opts *sql.TxOptions) (dialect.Tx, error) {
	beginner, ok := d.inner.(interface {
		BeginTx(context.Context, *sql.TxOptions) (dialect.Tx, error)
	})
	if !ok {
		return nil, fmt.Errorf("ent driver does not support SQL transaction options")
	}
	tx, err := beginner.BeginTx(ctx, opts)
	logCallTo(d.log, ctx, "ent.tx.begin", "", 0, err)
	if err != nil {
		return nil, err
	}
	return &tracingTx{inner: tx, log: d.log, ctx: ctx}, nil
}

func (d *tracingDriver) Close() error    { return d.inner.Close() }
func (d *tracingDriver) Dialect() string { return d.inner.Dialect() }

// tracingTx wraps a dialect.Tx and forwards trace context to per-call logs.
// ctx captured at Begin time is reused for Commit/Rollback log correlation.
type tracingTx struct {
	inner dialect.Tx
	log   *slog.Logger
	ctx   context.Context
}

func (t *tracingTx) Query(ctx context.Context, query string, args, v any) error {
	start := time.Now()
	err := t.inner.Query(ctx, query, args, v)
	logCallTo(t.log, ctx, "ent.tx.query", query, time.Since(start), err)
	return err
}

func (t *tracingTx) Exec(ctx context.Context, query string, args, v any) error {
	start := time.Now()
	err := t.inner.Exec(ctx, query, args, v)
	logCallTo(t.log, ctx, "ent.tx.exec", query, time.Since(start), err)
	return err
}

func (t *tracingTx) Commit() error {
	err := t.inner.Commit()
	logCallTo(t.log, t.ctx, "ent.tx.commit", "", 0, err)
	return err
}

func (t *tracingTx) Rollback() error {
	err := t.inner.Rollback()
	logCallTo(t.log, t.ctx, "ent.tx.rollback", "", 0, err)
	return err
}

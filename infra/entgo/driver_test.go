package ent

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	"log/slog"

	dbv1 "github.com/Servora-Kit/servora/api/go/servora/infra/db/v1"
)

func TestNewDriverRejectsInvalidConfiguration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     *dbv1.Database
		options []DriverOption
		want    string
	}{
		{name: "nil database", want: "database configuration is nil"},
		{name: "empty driver", cfg: databaseConfig("", "source"), want: "database driver is empty"},
		{name: "unsupported driver", cfg: databaseConfig("oracle", "source"), want: "unsupported database driver"},
		{name: "empty source", cfg: databaseConfig("sqlite", ""), want: "database source is empty"},
		{name: "nil external database", cfg: databaseConfig("sqlite", ""), options: []DriverOption{WithDB(nil)}, want: "external sql.DB is nil"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewDriver(test.cfg, test.options...)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("NewDriver() error = %v, want containing %q", err, test.want)
			}
		})
	}
}

func TestNewDriverUsesBorrowedDBWithoutClosingIt(t *testing.T) {
	t.Parallel()

	db := sql.OpenDB(stubConnector{})
	t.Cleanup(func() { _ = db.Close() })
	if err := db.PingContext(context.Background()); err != nil {
		t.Fatalf("prime stub DB: %v", err)
	}

	drv, err := NewDriver(
		databaseConfig("postgresql", ""),
		WithDB(db),
		WithTracing(slog.New(slog.DiscardHandler)),
	)
	if err != nil {
		t.Fatalf("NewDriver: %v", err)
	}
	if got := drv.Dialect(); got != dialect.Postgres {
		t.Fatalf("Dialect() = %q, want %q", got, dialect.Postgres)
	}
	if err := drv.Close(); err != nil {
		t.Fatalf("Close borrowed driver: %v", err)
	}
	if err := db.PingContext(context.Background()); err != nil {
		t.Fatalf("borrowed DB was closed: %v", err)
	}
}

func TestManagedDriverCloseOwnership(t *testing.T) {
	t.Parallel()

	inner := &closeTrackingDriver{}
	if err := manageDriver(inner, false).Close(); err != nil {
		t.Fatalf("borrowed Close: %v", err)
	}
	if inner.closeCalls != 0 {
		t.Fatalf("borrowed driver close calls = %d, want 0", inner.closeCalls)
	}
	if err := manageDriver(inner, true).Close(); err != nil {
		t.Fatalf("owned Close: %v", err)
	}
	if inner.closeCalls != 1 {
		t.Fatalf("owned driver close calls = %d, want 1", inner.closeCalls)
	}
}

func databaseConfig(driverName, source string) *dbv1.Database {
	return &dbv1.Database{Driver: driverName, Source: source}
}

type closeTrackingDriver struct {
	dialect.Driver
	closeCalls int
}

func (driver *closeTrackingDriver) Close() error {
	driver.closeCalls++
	return nil
}

func (driver *closeTrackingDriver) Dialect() string { return dialect.SQLite }

type stubConnector struct{}

func (stubConnector) Connect(context.Context) (driver.Conn, error) { return &stubConn{}, nil }
func (stubConnector) Driver() driver.Driver                        { return stubDriver{} }

type stubDriver struct{}

func (stubDriver) Open(string) (driver.Conn, error) { return &stubConn{}, nil }

type stubConn struct{}

func (*stubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not implemented") }
func (*stubConn) Close() error                        { return nil }
func (*stubConn) Begin() (driver.Tx, error)           { return nil, errors.New("not implemented") }
func (*stubConn) Ping(context.Context) error          { return nil }
func (*stubConn) ResetSession(context.Context) error  { return nil }
func (*stubConn) IsValid() bool                       { return true }

var _ driver.Pinger = (*stubConn)(nil)
var _ driver.SessionResetter = (*stubConn)(nil)
var _ driver.Validator = (*stubConn)(nil)
var _ io.Closer = (*stubConn)(nil)

type optionsDriver struct {
	dialect.Driver
	ctx  context.Context
	opts *sql.TxOptions
	tx   *fakeTx
	err  error
}

func (d *optionsDriver) BeginTx(ctx context.Context, opts *sql.TxOptions) (dialect.Tx, error) {
	d.ctx, d.opts = ctx, opts
	return d.tx, d.err
}

func TestDriverWrappersPreserveTransactionOptions(t *testing.T) {
	for _, tracing := range []bool{false, true} {
		t.Run(fmt.Sprint(tracing), func(t *testing.T) {
			inner := &optionsDriver{tx: &fakeTx{}}
			wrapped := manageDriver(inner, false)
			if tracing {
				wrapped = wrapWithTracing(wrapped, slog.New(slog.DiscardHandler))
			}
			beginner, ok := wrapped.(interface {
				BeginTx(context.Context, *sql.TxOptions) (dialect.Tx, error)
			})
			if !ok {
				t.Fatal("wrapped driver does not expose BeginTx")
			}
			opts := &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}
			tx, err := beginner.BeginTx(t.Context(), opts)
			if err != nil || inner.opts != opts || inner.ctx != t.Context() {
				t.Fatalf("BeginTx lost options/context: %v", err)
			}
			if err := tx.Commit(); err != nil || !inner.tx.committed {
				t.Fatalf("commit not forwarded: %v", err)
			}
			inner.err = errors.New("begin failed")
			if _, err := beginner.BeginTx(t.Context(), opts); !errors.Is(err, inner.err) {
				t.Fatalf("BeginTx error lost: %v", err)
			}
		})
	}
}

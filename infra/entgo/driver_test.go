package ent

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	dbv1 "github.com/Servora-Kit/servora/api/go/servora/infra/db/v1"
	"google.golang.org/protobuf/proto"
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
		{name: "empty dsn", cfg: &dbv1.Database{}, want: "dsn"},
		{name: "missing scheme", cfg: &dbv1.Database{Dsn: "localhost:5432/app"}, want: "scheme prefix"},
		{name: "empty target after scheme", cfg: &dbv1.Database{Dsn: "postgres://"}, want: "target is empty"},
		{name: "unsupported scheme", cfg: &dbv1.Database{Dsn: "oracle://localhost:1521/xe"}, want: "unsupported database dsn scheme"},
		{name: "invalid mysql url without host", cfg: &dbv1.Database{Dsn: "mysql:///onlydb"}, want: "invalid mysql dsn URL"},
		{name: "nil driver option", cfg: &dbv1.Database{Dsn: "sqlite://:memory:"}, options: []DriverOption{nil}, want: "driver option 0 is nil"},
		{name: "nil external database", cfg: &dbv1.Database{Dsn: "sqlite://:memory:"}, options: []DriverOption{WithDB(nil)}, want: "external sql.DB is nil"},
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

func TestResolveDSNSchemesAndNormalization(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		dsn            string
		wantSQLDriver  string
		wantEntDialect string
		wantDriverDSN  string
	}{
		{
			name:           "postgres URL",
			dsn:            "postgres://postgres:secret@127.0.0.1:5432/identity?sslmode=disable",
			wantSQLDriver:  "pgx",
			wantEntDialect: dialect.Postgres,
			wantDriverDSN:  "postgres://postgres:secret@127.0.0.1:5432/identity?sslmode=disable",
		},
		{
			name:           "postgresql URL",
			dsn:            "postgresql://postgres:secret@127.0.0.1:5432/app",
			wantSQLDriver:  "pgx",
			wantEntDialect: dialect.Postgres,
			wantDriverDSN:  "postgresql://postgres:secret@127.0.0.1:5432/app",
		},
		{
			name:           "pgx URL normalized to postgres scheme",
			dsn:            "pgx://postgres:secret@127.0.0.1:5432/app",
			wantSQLDriver:  "pgx",
			wantEntDialect: dialect.Postgres,
			wantDriverDSN:  "postgres://postgres:secret@127.0.0.1:5432/app",
		},
		{
			name:           "mysql standard URL with encoded password and query",
			dsn:            "mysql://root:p%40ss%3A1@127.0.0.1:3306/app?parseTime=true&charset=utf8mb4",
			wantSQLDriver:  "mysql",
			wantEntDialect: dialect.MySQL,
			wantDriverDSN:  "root:p@ss:1@tcp(127.0.0.1:3306)/app?parseTime=true&charset=utf8mb4",
		},
		{
			name:           "mysql native tcp syntax prefixed with scheme",
			dsn:            "mysql://root:pass@tcp(127.0.0.1:3306)/app?parseTime=true",
			wantSQLDriver:  "mysql",
			wantEntDialect: dialect.MySQL,
			wantDriverDSN:  "root:pass@tcp(127.0.0.1:3306)/app?parseTime=true",
		},
		{
			name:           "mysql native unix socket syntax prefixed with scheme",
			dsn:            "mysql://root:pass@unix(/tmp/mysql.sock)/app",
			wantSQLDriver:  "mysql",
			wantEntDialect: dialect.MySQL,
			wantDriverDSN:  "root:pass@unix(/tmp/mysql.sock)/app",
		},
		{
			name:           "sqlite memory URI",
			dsn:            "sqlite://file:ent_test?mode=memory&cache=shared&_fk=1",
			wantSQLDriver:  "sqlite3",
			wantEntDialect: dialect.SQLite,
			wantDriverDSN:  "file:ent_test?mode=memory&cache=shared&_fk=1",
		},
		{
			name:           "sqlite3 absolute file path",
			dsn:            "sqlite3:///tmp/servora.db?_fk=1",
			wantSQLDriver:  "sqlite3",
			wantEntDialect: dialect.SQLite,
			wantDriverDSN:  "/tmp/servora.db?_fk=1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &dbv1.Database{Dsn: tc.dsn}
			before := proto.Clone(cfg)

			gotDriver, gotDialect, gotDSN, err := resolveDSN(cfg)
			if err != nil {
				t.Fatalf("resolveDSN() error = %v", err)
			}
			if !proto.Equal(cfg, before) {
				t.Fatal("resolveDSN mutated input config")
			}
			if gotDriver != tc.wantSQLDriver || gotDialect != tc.wantEntDialect || gotDSN != tc.wantDriverDSN {
				t.Fatalf("resolveDSN() = (%q, %q, %q), want (%q, %q, %q)",
					gotDriver, gotDialect, gotDSN, tc.wantSQLDriver, tc.wantEntDialect, tc.wantDriverDSN)
			}
		})
	}
}

func TestDatabaseRedactHidesDSN(t *testing.T) {
	t.Parallel()

	cfg := &dbv1.Database{Dsn: "postgres://admin:top-secret-pwd@10.0.0.5:5432/prod"}
	if redacted := cfg.Redact(); strings.Contains(redacted, "top-secret-pwd") {
		t.Fatalf("Redact() leaked DSN credentials: %s", redacted)
	}
}

func TestOpenDBAndRequiredDialect(t *testing.T) {
	t.Parallel()

	cfg := &dbv1.Database{Dsn: "sqlite://file:opendb_test?mode=memory&cache=shared"}
	if _, _, err := OpenDB(cfg, WithRequiredDialect(dialect.Postgres)); err == nil || !strings.Contains(err.Error(), "required dialect") {
		t.Fatalf("OpenDB(sqlite with required postgres) error = %v, want dialect mismatch", err)
	}

	db, cleanup, err := OpenDB(cfg, WithRequiredDialect(dialect.SQLite), WithPingTimeout(2*time.Second))
	if err != nil {
		t.Fatalf("OpenDB(sqlite) error = %v", err)
	}
	defer cleanup()

	if err := db.PingContext(context.Background()); err != nil {
		t.Fatalf("Ping opened sqlite DB: %v", err)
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
		&dbv1.Database{Dsn: "postgres://postgres:postgres@localhost:5432/test"},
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

// Package ent 提供基于 servora.infra.db.v1.Database 配置的 SQL 连接池构造、Ent SQL driver 构造与 OTel 链路关联日志包装；
// WithDB 仅借用外部连接池，不接管其关闭生命周期。
package ent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbv1 "github.com/Servora-Kit/servora/api/go/servora/infra/db/v1"
	"google.golang.org/protobuf/proto"
)

const defaultPingTimeout = 10 * time.Second

// OpenOption configures OpenDB.
type OpenOption func(*openConfig)

type openConfig struct {
	requiredDialect string
	pingTimeout     time.Duration
}

// WithRequiredDialect restricts OpenDB to a specific Ent SQL dialect (such as dialect.Postgres).
func WithRequiredDialect(entDialect string) OpenOption {
	return func(c *openConfig) {
		c.requiredDialect = strings.TrimSpace(entDialect)
	}
}

// WithPingTimeout overrides the initial connectivity Ping timeout used by OpenDB (default 10s).
func WithPingTimeout(timeout time.Duration) OpenOption {
	return func(c *openConfig) {
		c.pingTimeout = timeout
	}
}

// OpenDB validates cfg's scheme-prefixed DSN, opens a database/sql pool, verifies connectivity via Ping,
// and returns the pool along with its Close cleanup function.
// Callers must blank-import the corresponding database/sql driver package (for example pgx/v5/stdlib).
func OpenDB(cfg *dbv1.Database, opts ...OpenOption) (*sql.DB, func(), error) {
	o := openConfig{pingTimeout: defaultPingTimeout}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	sqlDriver, entDialect, driverDSN, err := resolveDSN(cfg)
	if err != nil {
		return nil, nil, err
	}
	if o.requiredDialect != "" && entDialect != o.requiredDialect {
		return nil, nil, fmt.Errorf("entgo: database dialect %q does not match required dialect %q", entDialect, o.requiredDialect)
	}

	db, err := sql.Open(sqlDriver, driverDSN)
	if err != nil {
		return nil, nil, fmt.Errorf("entgo: open %s database: %w", entDialect, err)
	}

	pingCtx := context.Background()
	var cancel context.CancelFunc
	if o.pingTimeout > 0 {
		pingCtx, cancel = context.WithTimeout(pingCtx, o.pingTimeout)
		defer cancel()
	}
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("entgo: ping %s database: %w", entDialect, err)
	}

	return db, func() { _ = db.Close() }, nil
}

// DriverOption configures NewDriver.
type DriverOption interface {
	apply(*driverConfig) error
}

type driverOption func(*driverConfig) error

func (option driverOption) apply(config *driverConfig) error { return option(config) }

type driverConfig struct {
	db     *sql.DB
	trace  bool
	log    *slog.Logger
	ownsDB bool
}

// WithDB uses an existing database/sql pool. The returned Ent driver borrows
// the pool: closing the Ent driver does not close db.
func WithDB(db *sql.DB) DriverOption {
	return driverOption(func(config *driverConfig) error {
		if db == nil {
			return fmt.Errorf("external sql.DB is nil")
		}
		config.db = db
		config.ownsDB = false
		return nil
	})
}

// WithTracing enables trace-correlated SQL logging via slog. A nil logger
// disables output while preserving the same driver composition.
func WithTracing(log *slog.Logger) DriverOption {
	return driverOption(func(config *driverConfig) error {
		config.trace = true
		config.log = log
		return nil
	})
}

// NewDriver creates an Ent SQL driver from the shared scheme-prefixed database DSN configuration.
// Without WithDB, NewDriver opens and owns a database/sql pool, so Close closes it.
// WithDB supplies a borrowed pool whose lifecycle remains with the caller.
// Callers opening an internal pool must blank-import its database/sql driver.
func NewDriver(cfg *dbv1.Database, options ...DriverOption) (dialect.Driver, error) {
	sqlDriver, entDialect, driverDSN, err := resolveDSN(cfg)
	if err != nil {
		return nil, err
	}

	config := driverConfig{}
	for index, option := range options {
		if option == nil {
			return nil, fmt.Errorf("driver option %d is nil", index)
		}
		if err := option.apply(&config); err != nil {
			return nil, fmt.Errorf("apply driver option %d: %w", index, err)
		}
	}
	if config.db == nil {
		config.db, err = sql.Open(sqlDriver, driverDSN)
		if err != nil {
			return nil, fmt.Errorf("open %s database: %w", entDialect, err)
		}
		config.ownsDB = true
	}

	result := manageDriver(entsql.OpenDB(entDialect, config.db), config.ownsDB)
	if config.trace {
		result = wrapWithTracing(result, config.log)
	}
	return result, nil
}

func resolveDSN(cfg *dbv1.Database) (sqlDriver, entDialect, driverDSN string, err error) {
	if cfg == nil {
		return "", "", "", errors.New("database configuration is nil")
	}
	cloned := proto.Clone(cfg).(*dbv1.Database)
	if err := cloned.Apply(); err != nil {
		return "", "", "", fmt.Errorf("database configuration: %w", err)
	}

	raw := strings.TrimSpace(cloned.GetDsn())
	scheme, rest, ok := strings.Cut(raw, "://")
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	if !ok || scheme == "" {
		return "", "", "", errors.New("database dsn must include a scheme prefix (postgres://, mysql://, or sqlite://)")
	}
	if strings.TrimSpace(rest) == "" {
		return "", "", "", fmt.Errorf("database %s dsn target is empty", scheme)
	}

	switch scheme {
	case "postgres", "postgresql":
		return "pgx", dialect.Postgres, raw, nil
	case "pgx":
		return "pgx", dialect.Postgres, "postgres://" + rest, nil
	case "mysql":
		normalized, err := normalizeMySQLDSN(raw, rest)
		if err != nil {
			return "", "", "", err
		}
		return "mysql", dialect.MySQL, normalized, nil
	case "sqlite", "sqlite3":
		return "sqlite3", dialect.SQLite, rest, nil
	default:
		return "", "", "", fmt.Errorf("unsupported database dsn scheme %q", scheme)
	}
}

func normalizeMySQLDSN(raw, rest string) (string, error) {
	beforeQuery, _, _ := strings.Cut(rest, "?")
	if lastSlash := strings.LastIndexByte(beforeQuery, '/'); lastSlash > 0 {
		authority := beforeQuery[:lastSlash]
		if strings.HasSuffix(authority, ")") && strings.Contains(authority, "(") {
			return rest, nil
		}
	}

	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("invalid mysql dsn URL")
	}

	var b strings.Builder
	if u.User != nil {
		b.WriteString(u.User.Username())
		if pass, hasPass := u.User.Password(); hasPass {
			b.WriteByte(':')
			b.WriteString(pass)
		}
		b.WriteByte('@')
	}
	b.WriteString("tcp(")
	b.WriteString(u.Host)
	b.WriteByte(')')
	if u.Path == "" {
		b.WriteByte('/')
	} else {
		b.WriteString(u.Path)
	}
	if u.RawQuery != "" {
		b.WriteByte('?')
		b.WriteString(u.RawQuery)
	}
	return b.String(), nil
}

type managedDriver struct {
	dialect.Driver
	owns bool
}

func manageDriver(inner dialect.Driver, owns bool) dialect.Driver {
	return &managedDriver{Driver: inner, owns: owns}
}

func (driver *managedDriver) Close() error {
	if !driver.owns {
		return nil
	}
	return driver.Driver.Close()
}

// BeginTx preserves Ent's optional SQL transaction interface through ownership wrapping.
func (driver *managedDriver) BeginTx(ctx context.Context, opts *sql.TxOptions) (dialect.Tx, error) {
	beginner, ok := driver.Driver.(interface {
		BeginTx(context.Context, *sql.TxOptions) (dialect.Tx, error)
	})
	if !ok {
		return nil, fmt.Errorf("ent driver does not support SQL transaction options")
	}
	return beginner.BeginTx(ctx, opts)
}

// Package clickhouse maps Servora ClickHouse configuration to the official
// clickhouse-go/v2 native driver connection.
package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	clickhousepb "github.com/Servora-Kit/servora/api/go/servora/infra/clickhouse/v1"
	svrtls "github.com/Servora-Kit/servora/security/tls"
	"google.golang.org/protobuf/proto"
)

// New opens and validates a required ClickHouse connection from generated
// Servora config, returning the connection and a cleanup function.
func New(cfg *clickhousepb.ClickHouse) (driver.Conn, func(), error) {
	if cfg == nil {
		return nil, nil, errors.New("clickhouse: config must not be nil")
	}

	config := proto.Clone(cfg).(*clickhousepb.ClickHouse)
	if err := config.Apply(); err != nil {
		return nil, nil, fmt.Errorf("clickhouse: config: %w", err)
	}
	for i, addr := range config.GetAddrs() {
		if strings.TrimSpace(addr) == "" {
			return nil, nil, fmt.Errorf("clickhouse: addrs[%d] must not be empty", i)
		}
	}

	opts := &clickhouse.Options{
		Addr: config.GetAddrs(),
		Auth: clickhouse.Auth{
			Database: config.GetDatabase(),
			Username: config.GetUsername(),
			Password: config.GetPassword(),
		},
		DialTimeout:      config.GetDialTimeout().AsDuration(),
		ReadTimeout:      config.GetReadTimeout().AsDuration(),
		MaxOpenConns:     int(config.GetMaxOpenConns()),
		MaxIdleConns:     int(config.GetMaxIdleConns()),
		ConnMaxLifetime:  config.GetConnMaxLifetime().AsDuration(),
		ConnOpenStrategy: clickhouse.ConnOpenInOrder,
	}

	tlsCfg, err := svrtls.BuildClientTLS(config.GetTls())
	if err != nil {
		return nil, nil, fmt.Errorf("build ClickHouse TLS config: %w", err)
	}
	opts.TLS = tlsCfg

	switch config.GetCompression() {
	case clickhousepb.Compression_COMPRESSION_LZ4:
		opts.Compression = &clickhouse.Compression{Method: clickhouse.CompressionLZ4}
	case clickhousepb.Compression_COMPRESSION_LZ4HC:
		opts.Compression = &clickhouse.Compression{Method: clickhouse.CompressionLZ4HC}
	case clickhousepb.Compression_COMPRESSION_ZSTD:
		opts.Compression = &clickhouse.Compression{Method: clickhouse.CompressionZSTD}
	}

	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, nil, fmt.Errorf("open ClickHouse: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(context.Background(), config.GetDialTimeout().AsDuration())
	defer cancel()
	if err := conn.Ping(pingCtx); err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("ping ClickHouse: %w", err)
	}

	return conn, func() { _ = conn.Close() }, nil
}

// NewOptional opens an optional ClickHouse connection from generated Servora config.
//
// Return semantics:
//   - (nil, noop, nil) — ClickHouse is not configured (cfg nil or addrs all blank).
//   - (nil, nil, err)  — configured but validation or connection/ping failed.
//   - (conn, cleanup, nil) — connected successfully; caller invokes cleanup on shutdown.
func NewOptional(cfg *clickhousepb.ClickHouse) (driver.Conn, func(), error) {
	if cfg == nil || !slices.ContainsFunc(cfg.GetAddrs(), func(s string) bool { return strings.TrimSpace(s) != "" }) {
		return nil, func() {}, nil
	}
	return New(cfg)
}

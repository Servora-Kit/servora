package clickhouse

import (
	"strings"
	"testing"
	"time"

	clickhousepb "github.com/Servora-Kit/servora/api/go/servora/infra/clickhouse/v1"
	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
	"google.golang.org/protobuf/types/known/durationpb"
)

func TestNewAndNewOptionalAbsent(t *testing.T) {
	conn, cleanup, err := NewOptional(nil)
	if err != nil || conn != nil || cleanup == nil {
		t.Fatalf("NewOptional(nil) = (%v, %t, %v), want (nil, true, nil)", conn, cleanup != nil, err)
	}
	cleanup()

	conn, cleanup, err = NewOptional(&clickhousepb.ClickHouse{})
	if err != nil || conn != nil || cleanup == nil {
		t.Fatalf("NewOptional(empty) = (%v, %t, %v), want (nil, true, nil)", conn, cleanup != nil, err)
	}
	cleanup()

	conn, cleanup, err = NewOptional(&clickhousepb.ClickHouse{Addrs: []string{""}})
	if err != nil || conn != nil || cleanup == nil {
		t.Fatalf("NewOptional(blank placeholder) = (%v, %t, %v), want (nil, true, nil)", conn, cleanup != nil, err)
	}
	cleanup()

	if _, _, err := New(nil); err == nil {
		t.Fatal("New(nil) succeeded, want error")
	}
	if _, _, err := New(&clickhousepb.ClickHouse{}); err == nil {
		t.Fatal("New(empty) succeeded, want error")
	}
	if _, _, err := New(&clickhousepb.ClickHouse{Addrs: []string{""}}); err == nil {
		t.Fatal("New(blank placeholder) succeeded, want error")
	}
}

func TestClickHouseProtoDefaultsValidationAndRedaction(t *testing.T) {
	cfg := &clickhousepb.ClickHouse{
		Addrs:    []string{"127.0.0.1:9000"},
		Password: "super-secret-ch-password",
	}
	if err := cfg.Apply(); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if got := cfg.GetDialTimeout().AsDuration(); got != 10*time.Second {
		t.Fatalf("DialTimeout = %s, want 10s", got)
	}
	if got := cfg.GetReadTimeout().AsDuration(); got != 30*time.Second {
		t.Fatalf("ReadTimeout = %s, want 30s", got)
	}
	if cfg.GetMaxOpenConns() != 10 {
		t.Fatalf("MaxOpenConns = %d, want 10", cfg.GetMaxOpenConns())
	}
	if cfg.GetMaxIdleConns() != 5 {
		t.Fatalf("MaxIdleConns = %d, want 5", cfg.GetMaxIdleConns())
	}
	if got := cfg.GetConnMaxLifetime().AsDuration(); got != 5*time.Minute {
		t.Fatalf("ConnMaxLifetime = %s, want 5m", got)
	}
	if cfg.GetCompression() != clickhousepb.Compression_COMPRESSION_UNSPECIFIED {
		t.Fatalf("Compression = %v, want COMPRESSION_UNSPECIFIED", cfg.GetCompression())
	}
	if redacted := cfg.Redact(); strings.Contains(redacted, "super-secret-ch-password") {
		t.Fatalf("Redact() leaked password: %s", redacted)
	}
}

func TestNewCompressionVariantsAndPingError(t *testing.T) {
	modes := []clickhousepb.Compression{
		clickhousepb.Compression_COMPRESSION_UNSPECIFIED,
		clickhousepb.Compression_COMPRESSION_NONE,
		clickhousepb.Compression_COMPRESSION_LZ4,
		clickhousepb.Compression_COMPRESSION_LZ4HC,
		clickhousepb.Compression_COMPRESSION_ZSTD,
	}
	for _, mode := range modes {
		t.Run(mode.String(), func(t *testing.T) {
			cfg := &clickhousepb.ClickHouse{
				Addrs:       []string{"127.0.0.1:1"},
				DialTimeout: durationpb.New(50 * time.Millisecond),
				Compression: mode,
			}

			conn, cleanup, err := New(cfg)
			if err == nil || !strings.Contains(err.Error(), "ping ClickHouse") {
				if cleanup != nil {
					cleanup()
				}
				t.Fatalf("New(%v) error = %v, want ping error (not compression error)", mode, err)
			}
			if conn != nil || cleanup != nil {
				t.Fatalf("New() returned conn=%t cleanup=%t on error", conn != nil, cleanup != nil)
			}
		})
	}
}

func TestNewRejectsInvalidTLS(t *testing.T) {
	cfg := &clickhousepb.ClickHouse{
		Addrs: []string{"127.0.0.1:9000"},
		Tls: &tlspb.TLS{
			Enable:   true,
			CertPath: "client.crt",
		},
	}

	conn, cleanup, err := New(cfg)
	if err == nil {
		if cleanup != nil {
			cleanup()
		}
		t.Fatal("New() error = nil, want TLS validation error")
	}
	if conn != nil || cleanup != nil {
		t.Fatalf("New() returned conn=%t cleanup=%t on TLS error", conn != nil, cleanup != nil)
	}
}

func TestNewRejectsUnknownCompressionWithoutMutatingInput(t *testing.T) {
	cfg := &clickhousepb.ClickHouse{
		Addrs:       []string{"127.0.0.1:9000"},
		Compression: clickhousepb.Compression(99),
	}

	_, _, err := New(cfg)
	if err == nil || !strings.Contains(err.Error(), "compression") {
		t.Fatalf("New() error = %v, want compression validation error", err)
	}
	if cfg.GetDialTimeout() != nil || cfg.GetReadTimeout() != nil || cfg.GetCompression() != clickhousepb.Compression(99) {
		t.Fatalf("config mutated after failed construction: %#v", cfg)
	}
}

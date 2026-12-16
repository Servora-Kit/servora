package redis

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	stdtls "crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	redispb "github.com/Servora-Kit/servora/api/go/servora/infra/redis/v1"
	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
	"github.com/alicebob/miniredis/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
)

func TestNewOptionalNilOrBlankAddr(t *testing.T) {
	t.Parallel()

	client, cleanup, err := NewOptional(nil)
	if err != nil || client != nil || cleanup == nil {
		t.Fatalf("NewOptional(nil) = (%v, %t, %v), want (nil, true, nil)", client, cleanup != nil, err)
	}
	cleanup()

	client, cleanup, err = NewOptional(&redispb.Redis{Addr: "   "})
	if err != nil || client != nil || cleanup == nil {
		t.Fatalf("NewOptional(blank) = (%v, %t, %v), want (nil, true, nil)", client, cleanup != nil, err)
	}
	cleanup()

	mr := miniredis.RunT(t)
	cfg := &redispb.Redis{Network: "tcp4", Addr: mr.Addr(), Password: "secret-redis-password"}
	mr.RequireAuth("secret-redis-password")
	before := proto.Clone(cfg)

	client, cleanup, err = NewOptional(cfg)
	if err != nil || client == nil || cleanup == nil {
		t.Fatalf("NewOptional(miniredis) = (%v, %t, %v), want connected client", client, cleanup != nil, err)
	}
	defer cleanup()

	if !proto.Equal(cfg, before) {
		t.Fatalf("NewOptional mutated input config: %#v", cfg)
	}
	opts := client.Options()
	if opts.Network != "tcp4" {
		t.Fatalf("go-redis network = %q, want tcp4", opts.Network)
	}
	if opts.DialTimeout != 5*time.Second || opts.ReadTimeout != 3*time.Second || opts.WriteTimeout != 3*time.Second {
		t.Fatalf("timeouts = (%v, %v, %v), want Proto defaults (5s, 3s, 3s)", opts.DialTimeout, opts.ReadTimeout, opts.WriteTimeout)
	}
	if redacted := cfg.Redact(); strings.Contains(redacted, "secret-redis-password") {
		t.Fatalf("Redact() leaked password: %s", redacted)
	}
}

func TestRedisProtoApplyPreservesExplicitZeroTimeout(t *testing.T) {
	t.Parallel()

	cfg := &redispb.Redis{
		Addr:         "localhost:6379",
		DialTimeout:  durationpb.New(0),
		ReadTimeout:  durationpb.New(0),
		WriteTimeout: durationpb.New(0),
	}
	if err := cfg.Apply(); err != nil {
		t.Fatal(err)
	}
	if cfg.GetDialTimeout().AsDuration() != 0 || cfg.GetReadTimeout().AsDuration() != 0 || cfg.GetWriteTimeout().AsDuration() != 0 {
		t.Fatalf("explicit zero was overwritten: dial=%v read=%v write=%v",
			cfg.GetDialTimeout().AsDuration(), cfg.GetReadTimeout().AsDuration(), cfg.GetWriteTimeout().AsDuration())
	}
}

func TestNewTLSUsesAddrHostAndRejectsMissingPort(t *testing.T) {
	t.Parallel()

	if _, _, err := New(nil); err == nil || !strings.Contains(err.Error(), "nil") {
		t.Fatalf("New(nil) error = %v, want nil error", err)
	}

	if _, _, err := New(&redispb.Redis{
		Addr: "redis.internal",
		Tls:  &tlspb.TLS{Enable: true},
	}); err == nil || !strings.Contains(err.Error(), "host:port") {
		t.Fatalf("New(TLS without port) error = %v, want host:port error", err)
	}

	serverTLS, caPath := newLoopbackTLSServerConfig(t)
	mr := miniredis.NewMiniRedis()
	if err := mr.StartTLS(serverTLS); err != nil {
		t.Fatalf("StartTLS: %v", err)
	}
	t.Cleanup(mr.Close)

	client, cleanup, err := New(&redispb.Redis{
		Addr: mr.Addr(),
		Tls:  &tlspb.TLS{Enable: true, CaPath: caPath},
	})
	if err != nil {
		t.Fatalf("New(TLS) error = %v", err)
	}
	defer cleanup()

	host, _, _ := net.SplitHostPort(mr.Addr())
	if client.Options().TLSConfig == nil || client.Options().TLSConfig.ServerName != host || client.Options().TLSConfig.InsecureSkipVerify {
		t.Fatalf("unexpected TLSConfig: %#v", client.Options().TLSConfig)
	}
}

func TestNewReportsConnectionFailure(t *testing.T) {
	t.Parallel()

	client, cleanup, err := New(&redispb.Redis{
		Addr:         "127.0.0.1:1",
		DialTimeout:  durationpb.New(20 * time.Millisecond),
		ReadTimeout:  durationpb.New(20 * time.Millisecond),
		WriteTimeout: durationpb.New(20 * time.Millisecond),
	})
	if err == nil {
		if cleanup != nil {
			cleanup()
		}
		t.Fatal("New() error = nil, want connection failure")
	}
	if client != nil || cleanup != nil {
		t.Fatalf("New() returned client=%t cleanup=%t, want both nil", client != nil, cleanup != nil)
	}
	if !strings.Contains(err.Error(), "redis ping") {
		t.Fatalf("New() error = %v, want redis ping context", err)
	}
}

func newLoopbackTLSServerConfig(t *testing.T) (*stdtls.Config, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	pair, err := stdtls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return &stdtls.Config{
		Certificates: []stdtls.Certificate{pair},
		MinVersion:   stdtls.VersionTLS12,
	}, caPath
}

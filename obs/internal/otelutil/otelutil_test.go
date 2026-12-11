package otelutil

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	bootstrapv1 "github.com/Servora-Kit/servora/api/go/servora/bootstrap/v1"
	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"google.golang.org/protobuf/types/known/durationpb"
)

func TestNewResource(t *testing.T) {
	t.Run("full app fields", func(t *testing.T) {
		res := NewResource(&bootstrapv1.App{
			Name:    " iam.service ",
			Version: " v1.2.3 ",
			Env:     " prod ",
		})
		attrs := attrMap(res.Attributes())
		if got := attrs[string(semconv.ServiceNameKey)]; got != "iam.service" {
			t.Fatalf("service.name = %q, want iam.service", got)
		}
		if got := attrs[string(semconv.ServiceVersionKey)]; got != "v1.2.3" {
			t.Fatalf("service.version = %q, want v1.2.3", got)
		}
		if got := attrs[string(semconv.DeploymentEnvironmentNameKey)]; got != "prod" {
			t.Fatalf("deployment.environment.name = %q, want prod", got)
		}
	})

	t.Run("empty app uses default service name", func(t *testing.T) {
		res := NewResource(nil)
		attrs := attrMap(res.Attributes())
		if got := attrs[string(semconv.ServiceNameKey)]; got != defaultServiceName {
			t.Fatalf("service.name = %q, want %q", got, defaultServiceName)
		}
		if _, ok := attrs[string(semconv.ServiceVersionKey)]; ok {
			t.Fatal("unexpected empty service.version attribute")
		}
		if _, ok := attrs[string(semconv.DeploymentEnvironmentNameKey)]; ok {
			t.Fatal("unexpected empty deployment.environment.name attribute")
		}
	})
}

func TestMergeOtlp(t *testing.T) {
	t.Run("nil inputs", func(t *testing.T) {
		if got := MergeOtlp(nil, nil); got != nil {
			t.Fatalf("MergeOtlp(nil, nil) = %#v, want nil", got)
		}
	})

	t.Run("inherits base and merges headers", func(t *testing.T) {
		base := &obsv1.Otlp{
			Endpoint: "localhost:4317",
			Protocol: obsv1.OtlpProtocol_OTLP_PROTOCOL_GRPC,
			Insecure: true,
			Headers: map[string]string{
				"Authorization": "Basic base",
				"organization":  "default",
			},
			Timeout: durationpb.New(10 * time.Second),
		}
		override := &obsv1.Otlp{
			Headers: map[string]string{
				"stream-name":  "app-logs",
				"organization": "custom",
			},
		}

		got := MergeOtlp(base, override)
		if got.GetEndpoint() != "localhost:4317" || !got.GetInsecure() {
			t.Fatalf("expected inherited endpoint/insecure, got %#v", got)
		}
		if got.GetHeaders()["Authorization"] != "Basic base" || got.GetHeaders()["organization"] != "custom" || got.GetHeaders()["stream-name"] != "app-logs" {
			t.Fatalf("unexpected merged headers: %#v", got.GetHeaders())
		}
		if base.GetHeaders()["organization"] != "default" {
			t.Fatal("MergeOtlp must not mutate base headers")
		}
		if got.GetTimeout().AsDuration() != 10*time.Second {
			t.Fatalf("timeout = %v, want 10s", got.GetTimeout().AsDuration())
		}
	})

	t.Run("tls override clears inherited insecure", func(t *testing.T) {
		base := &obsv1.Otlp{Endpoint: "localhost:4317", Insecure: true}
		override := &obsv1.Otlp{
			Endpoint: "https://remote:4318",
			Protocol: obsv1.OtlpProtocol_OTLP_PROTOCOL_HTTP_PROTOBUF,
			Tls:      &tlspb.TLS{Enable: true, CaPath: "/tmp/ca.pem"},
			Timeout:  durationpb.New(3 * time.Second),
		}

		got := MergeOtlp(base, override)
		if got.GetInsecure() || !got.GetTls().GetEnable() || got.GetProtocol() != obsv1.OtlpProtocol_OTLP_PROTOCOL_HTTP_PROTOBUF {
			t.Fatalf("unexpected tls override result: %#v", got)
		}
		if got.GetTimeout().AsDuration() != 3*time.Second {
			t.Fatalf("timeout = %v, want 3s", got.GetTimeout().AsDuration())
		}
	})

	t.Run("explicit conflict on override is preserved for validation", func(t *testing.T) {
		base := &obsv1.Otlp{Endpoint: "localhost:4317"}
		override := &obsv1.Otlp{Insecure: true, Tls: &tlspb.TLS{Enable: true}}
		got := MergeOtlp(base, override)
		if !got.GetInsecure() || !got.GetTls().GetEnable() {
			t.Fatalf("expected conflict preserved, got %#v", got)
		}
	})
}

func TestResolveTransport(t *testing.T) {
	caPath := writeTestCAPEM(t)

	t.Run("host port with insecure headers and timeout", func(t *testing.T) {
		got, err := ResolveTransport(&obsv1.Otlp{
			Endpoint: " localhost:4317 ",
			Insecure: true,
			Headers: map[string]string{
				" Authorization ": " Basic dGVzdDp0ZXN0 ",
				"organization":    "default",
			},
			Timeout: durationpb.New(8 * time.Second),
		})
		if err != nil {
			t.Fatalf("ResolveTransport() error = %v", err)
		}
		if got.Endpoint != "localhost:4317" || got.IsURL || !got.Insecure || got.TLSConfig != nil || got.Timeout != 8*time.Second {
			t.Fatalf("unexpected transport: %#v", got)
		}
		if got.Headers["Authorization"] != "Basic dGVzdDp0ZXN0" || got.Headers["organization"] != "default" {
			t.Fatalf("unexpected headers: %#v", got.Headers)
		}
	})

	t.Run("http url sets IsURL and Insecure", func(t *testing.T) {
		got, err := ResolveTransport(&obsv1.Otlp{
			Endpoint: "http://openobserve:5080/api/default/v1/logs",
			Protocol: obsv1.OtlpProtocol_OTLP_PROTOCOL_HTTP_PROTOBUF,
		})
		if err != nil {
			t.Fatalf("ResolveTransport() error = %v", err)
		}
		if !got.IsURL || !got.Insecure {
			t.Fatalf("expected IsURL=true Insecure=true, got %#v", got)
		}
	})

	t.Run("https url with tls proto", func(t *testing.T) {
		got, err := ResolveTransport(&obsv1.Otlp{
			Endpoint: "https://otel.example.com/v1/traces",
			Tls:      &tlspb.TLS{Enable: true, CaPath: caPath},
		})
		if err != nil {
			t.Fatalf("ResolveTransport() error = %v", err)
		}
		if !got.IsURL || got.Insecure || got.TLSConfig == nil || got.TLSConfig.RootCAs == nil {
			t.Fatalf("expected https transport with RootCAs, got %#v", got)
		}
	})

	invalidCases := []struct {
		name string
		cfg  *obsv1.Otlp
	}{
		{name: "nil config", cfg: nil},
		{name: "empty endpoint", cfg: &obsv1.Otlp{}},
		{name: "unsupported scheme", cfg: &obsv1.Otlp{Endpoint: "ftp://otel:4317"}},
		{name: "missing url host", cfg: &obsv1.Otlp{Endpoint: "http:///v1/traces"}},
		{name: "insecure with tls", cfg: &obsv1.Otlp{Endpoint: "otel:4317", Insecure: true, Tls: &tlspb.TLS{Enable: true, CaPath: caPath}}},
		{name: "insecure with https url", cfg: &obsv1.Otlp{Endpoint: "https://otel:4318", Insecure: true}},
		{name: "tls with http url", cfg: &obsv1.Otlp{Endpoint: "http://otel:4318", Tls: &tlspb.TLS{Enable: true, CaPath: caPath}}},
		{name: "empty header key", cfg: &obsv1.Otlp{Endpoint: "otel:4317", Insecure: true, Headers: map[string]string{"  ": "val"}}},
		{name: "non-positive timeout", cfg: &obsv1.Otlp{Endpoint: "otel:4317", Insecure: true, Timeout: durationpb.New(0)}},
		{name: "missing ca file", cfg: &obsv1.Otlp{Endpoint: "otel:4317", Tls: &tlspb.TLS{Enable: true, CaPath: filepath.Join(t.TempDir(), "missing.pem")}}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ResolveTransport(tc.cfg); err == nil {
				t.Fatalf("ResolveTransport(%s) = nil error, want error", tc.name)
			}
		})
	}
}

func TestWithShutdownTimeout(t *testing.T) {
	ctx, cancel := WithShutdownTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("expected deadline to be set when parent has none")
	}

	existingDeadline := time.Now().Add(50 * time.Millisecond)
	parent, parentCancel := context.WithDeadline(context.Background(), existingDeadline)
	defer parentCancel()
	gotCtx, gotCancel := WithShutdownTimeout(parent, time.Hour)
	defer gotCancel()
	gotDeadline, ok := gotCtx.Deadline()
	if !ok || !gotDeadline.Equal(existingDeadline) {
		t.Fatalf("deadline = %v (ok=%t), want %v", gotDeadline, ok, existingDeadline)
	}
}

func attrMap(attrs []attribute.KeyValue) map[string]string {
	out := make(map[string]string, len(attrs))
	for _, a := range attrs {
		out[string(a.Key)] = a.Value.AsString()
	}
	return out
}

func writeTestCAPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write ca pem: %v", err)
	}
	return path
}

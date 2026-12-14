package consul

import (
	"path/filepath"
	"strings"
	"testing"

	consulv1 "github.com/Servora-Kit/servora/api/go/servora/infra/consul/v1"
	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
)

func TestNewClient_ValidationDefaultAndTLS(t *testing.T) {
	t.Parallel()

	if _, err := NewClient(nil); err == nil || !strings.Contains(err.Error(), "config is nil") {
		t.Fatalf("nil config error = %v", err)
	}

	cli, err := NewClient(&consulv1.Consul{Addr: "127.0.0.1:8500"})
	if err != nil || cli == nil {
		t.Fatalf("NewClient(valid) = %v, %v", cli, err)
	}

	for _, scheme := range []consulv1.Scheme{consulv1.Scheme_SCHEME_HTTP, consulv1.Scheme_SCHEME_HTTPS} {
		sCli, sErr := NewClient(&consulv1.Consul{Addr: "127.0.0.1:8500", Scheme: scheme})
		if sErr != nil || sCli == nil {
			t.Fatalf("NewClient(%v) = %v, %v", scheme, sCli, sErr)
		}
	}

	tlsCli, err := NewClient(&consulv1.Consul{
		Addr: "127.0.0.1:8501",
		Tls:  &tlspb.TLS{Enable: true},
	})
	if err != nil || tlsCli == nil {
		t.Fatalf("NewClient(tls) = %v, %v", tlsCli, err)
	}

	if _, err := NewClient(&consulv1.Consul{
		Addr:   "127.0.0.1:8501",
		Scheme: consulv1.Scheme_SCHEME_HTTP,
		Tls:    &tlspb.TLS{Enable: true},
	}); err == nil || !strings.Contains(err.Error(), "explicit http scheme") {
		t.Fatalf("http+tls conflict error = %v", err)
	}

	if _, err := NewClient(&consulv1.Consul{
		Addr:   "127.0.0.1:8500",
		Scheme: consulv1.Scheme(99),
	}); err == nil || !strings.Contains(err.Error(), "scheme") {
		t.Fatalf("undefined scheme error = %v", err)
	}

	if _, err := NewClient(&consulv1.Consul{
		Addr: "127.0.0.1:8501",
		Tls:  &tlspb.TLS{Enable: true, CaPath: filepath.Join(t.TempDir(), "missing.pem")},
	}); err == nil || !strings.Contains(err.Error(), "tls") {
		t.Fatalf("invalid tls error = %v", err)
	}
}

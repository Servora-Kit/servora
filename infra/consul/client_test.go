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

	tlsCli, err := NewClient(&consulv1.Consul{
		Addr: "127.0.0.1:8501",
		Tls:  &tlspb.TLS{Enable: true},
	})
	if err != nil || tlsCli == nil {
		t.Fatalf("NewClient(tls) = %v, %v", tlsCli, err)
	}

	if _, err := NewClient(&consulv1.Consul{
		Addr: "127.0.0.1:8501",
		Tls:  &tlspb.TLS{Enable: true, CaPath: filepath.Join(t.TempDir(), "missing.pem")},
	}); err == nil || !strings.Contains(err.Error(), "tls") {
		t.Fatalf("invalid tls error = %v", err)
	}
}

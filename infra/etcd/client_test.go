package etcd

import (
	"path/filepath"
	"strings"
	"testing"

	etcdv1 "github.com/Servora-Kit/servora/api/go/servora/infra/etcd/v1"
	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
)

func TestNewClient_ValidationErrors(t *testing.T) {
	t.Parallel()

	if _, err := NewClient(nil); err == nil || !strings.Contains(err.Error(), "config is nil") {
		t.Fatalf("nil config error = %v", err)
	}
	if _, err := NewClient(&etcdv1.Etcd{}); err == nil || !strings.Contains(err.Error(), "endpoints") {
		t.Fatalf("empty endpoints error = %v", err)
	}
	if _, err := NewClient(&etcdv1.Etcd{
		Endpoints: []string{"127.0.0.1:2379"},
		Tls:       &tlspb.TLS{Enable: true, CaPath: filepath.Join(t.TempDir(), "missing.pem")},
	}); err == nil || !strings.Contains(err.Error(), "tls") {
		t.Fatalf("invalid tls error = %v", err)
	}
}

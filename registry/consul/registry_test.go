package consul

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	consulv1 "github.com/Servora-Kit/servora/api/go/servora/infra/consul/v1"
	consulregv1 "github.com/Servora-Kit/servora/api/go/servora/registry/consul/v1"
	"github.com/Servora-Kit/servora/bootstrap"
	"google.golang.org/protobuf/proto"
)

func TestNewAndDriver_ValidationDormantAndConstruct(t *testing.T) {
	if _, err := New(nil); err == nil || !strings.Contains(err.Error(), "config is nil") {
		t.Fatalf("nil config error = %v", err)
	}
	if r, err := New(&consulregv1.Registry{Enable: proto.Bool(false)}); err != nil || r != nil {
		t.Fatalf("disabled New = (%v, %v), want (nil, nil)", r, err)
	}
	if _, err := New(&consulregv1.Registry{}); err == nil || !strings.Contains(err.Error(), "client is required") {
		t.Fatalf("missing client error = %v", err)
	}

	r, err := New(&consulregv1.Registry{
		Client: &consulv1.Consul{Addr: "127.0.0.1:8500"},
		Tags:   []string{"v1", "canary"},
	})
	if err != nil || r == nil {
		t.Fatalf("New(valid) = (%v, %v)", r, err)
	}

	yamlPath := filepath.Join(t.TempDir(), "bootstrap.yaml")
	if err := os.WriteFile(yamlPath, []byte("app:\n  name: svc\n  version: v1\nregistry:\n  consul:\n    enable: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, err := bootstrap.NewRuntime(yamlPath, bootstrap.WithRegistry(Driver()))
	if err != nil {
		t.Fatalf("NewRuntime(enable=false) error = %v", err)
	}
	if rt.Registrar != nil || rt.Discovery != nil {
		t.Fatal("expected nil Registrar/Discovery when enable=false")
	}
	_ = rt.Close(t.Context())
}

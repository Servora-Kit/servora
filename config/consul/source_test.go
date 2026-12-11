package consul

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	consulcfgv1 "github.com/Servora-Kit/servora/api/go/servora/config/consul/v1"
	consulv1 "github.com/Servora-Kit/servora/api/go/servora/infra/consul/v1"
	svrconfig "github.com/Servora-Kit/servora/config"
	"google.golang.org/protobuf/proto"
)

func TestNewSourceAndDriver_ValidationDormantAndConstruct(t *testing.T) {
	t.Parallel()

	if _, err := NewSource(nil); err == nil || !strings.Contains(err.Error(), "config is nil") {
		t.Fatalf("nil config error = %v", err)
	}

	disabled, err := NewSource(&consulcfgv1.Source{Enable: proto.Bool(false)})
	if err != nil || disabled != nil {
		t.Fatalf("disabled NewSource = (%v, %v), want (nil, nil)", disabled, err)
	}

	if _, err := NewSource(&consulcfgv1.Source{}); err == nil || !strings.Contains(err.Error(), "client is required") {
		t.Fatalf("missing client error = %v", err)
	}

	src, err := NewSource(&consulcfgv1.Source{
		Client: &consulv1.Consul{Addr: "127.0.0.1:8500"},
	})
	if err != nil || src == nil {
		t.Fatalf("NewSource(valid) = (%v, %v)", src, err)
	}

	yamlPath := filepath.Join(t.TempDir(), "bootstrap.yaml")
	if err := os.WriteFile(yamlPath, []byte("source:\n  consul:\n    enable: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := svrconfig.Load(yamlPath, svrconfig.WithRemoteSource(Driver()))
	if err != nil {
		t.Fatalf("Load(enable=false) error = %v", err)
	}
	_ = cfg.Close()
}

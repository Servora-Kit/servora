package etcd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	etcdcfgv1 "github.com/Servora-Kit/servora/api/go/servora/config/etcd/v1"
	svrconfig "github.com/Servora-Kit/servora/config"
	"google.golang.org/protobuf/proto"
)

func TestNewSourceAndDriver_ValidationAndDormant(t *testing.T) {
	t.Parallel()

	if _, err := NewSource(nil); err == nil || !strings.Contains(err.Error(), "config is nil") {
		t.Fatalf("nil config error = %v", err)
	}
	if _, err := New(nil, WithPath("/cfg")); err == nil || !strings.Contains(err.Error(), "client is nil") {
		t.Fatalf("nil client error = %v", err)
	}

	disabled, err := NewSource(&etcdcfgv1.Source{Enable: proto.Bool(false)})
	if err != nil || disabled != nil {
		t.Fatalf("disabled NewSource = (%v, %v), want (nil, nil)", disabled, err)
	}

	if _, err := NewSource(&etcdcfgv1.Source{}); err == nil || !strings.Contains(err.Error(), "client is required") {
		t.Fatalf("missing client error = %v", err)
	}

	yamlPath := filepath.Join(t.TempDir(), "bootstrap.yaml")
	if err := os.WriteFile(yamlPath, []byte("source:\n  etcd:\n    enable: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := svrconfig.Load(yamlPath, svrconfig.WithRemoteSource(Driver()))
	if err != nil {
		t.Fatalf("Load(enable=false) error = %v", err)
	}
	_ = cfg.Close()
}

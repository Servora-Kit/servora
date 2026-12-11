package etcd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	etcdregv1 "github.com/Servora-Kit/servora/api/go/servora/registry/etcd/v1"
	"github.com/Servora-Kit/servora/bootstrap"
	"google.golang.org/protobuf/proto"
)

func TestNewFromConfig_ValidationDormantAndJSONCodec(t *testing.T) {
	if _, err := NewFromConfig(nil); err == nil || !strings.Contains(err.Error(), "config is nil") {
		t.Fatalf("nil config error = %v", err)
	}
	if r, err := NewFromConfig(&etcdregv1.Registry{Enable: proto.Bool(false)}); err != nil || r != nil {
		t.Fatalf("disabled NewFromConfig = (%v, %v), want (nil, nil)", r, err)
	}
	if _, err := NewFromConfig(&etcdregv1.Registry{}); err == nil || !strings.Contains(err.Error(), "client is required") {
		t.Fatalf("missing client error = %v", err)
	}

	legacy := []byte(`{"id":"legacy-service","name":"legacy","version":"v1","metadata":{"region":"local"},"endpoints":["grpc://127.0.0.1:9001"]}`)
	service, err := unmarshal(legacy)
	if err != nil {
		t.Fatalf("unmarshal legacy service instance: %v", err)
	}
	if service.ID != "legacy-service" || service.Name != "legacy" || service.Metadata["region"] != "local" {
		t.Fatalf("unexpected service: %#v", service)
	}
	encoded, err := marshal(service)
	if err != nil {
		t.Fatalf("marshal service instance: %v", err)
	}
	decoded, err := unmarshal([]byte(encoded))
	if err != nil || decoded.ID != service.ID || decoded.Metadata["region"] != "local" {
		t.Fatalf("round-trip decoded = %#v, %v", decoded, err)
	}

	yamlPath := filepath.Join(t.TempDir(), "bootstrap.yaml")
	if err := os.WriteFile(yamlPath, []byte("app:\n  name: svc\n  version: v1\nregistry:\n  etcd:\n    enable: false\n"), 0o600); err != nil {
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

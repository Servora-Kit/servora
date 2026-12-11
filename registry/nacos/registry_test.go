package nacos

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	nacosregv1 "github.com/Servora-Kit/servora/api/go/servora/registry/nacos/v1"
	"github.com/Servora-Kit/servora/bootstrap"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	"google.golang.org/protobuf/proto"
)

type fakeNamingClient struct {
	closed atomic.Int32
}

func (f *fakeNamingClient) RegisterInstance(vo.RegisterInstanceParam) (bool, error) {
	return true, nil
}
func (f *fakeNamingClient) BatchRegisterInstance(vo.BatchRegisterInstanceParam) (bool, error) {
	return true, nil
}
func (f *fakeNamingClient) DeregisterInstance(vo.DeregisterInstanceParam) (bool, error) {
	return true, nil
}
func (f *fakeNamingClient) UpdateInstance(vo.UpdateInstanceParam) (bool, error) {
	return true, nil
}
func (f *fakeNamingClient) GetService(vo.GetServiceParam) (model.Service, error) {
	return model.Service{}, nil
}
func (f *fakeNamingClient) SelectAllInstances(vo.SelectAllInstancesParam) ([]model.Instance, error) {
	return nil, nil
}
func (f *fakeNamingClient) SelectInstances(vo.SelectInstancesParam) ([]model.Instance, error) {
	return nil, nil
}
func (f *fakeNamingClient) SelectOneHealthyInstance(vo.SelectOneHealthInstanceParam) (*model.Instance, error) {
	return nil, nil
}
func (f *fakeNamingClient) Subscribe(*vo.SubscribeParam) error   { return nil }
func (f *fakeNamingClient) Unsubscribe(*vo.SubscribeParam) error { return nil }
func (f *fakeNamingClient) GetAllServicesInfo(vo.GetAllServiceInfoParam) (model.ServiceList, error) {
	return model.ServiceList{}, nil
}
func (f *fakeNamingClient) ServerHealthy() bool { return true }
func (f *fakeNamingClient) CloseClient()        { f.closed.Add(1) }

func TestNewAndDriver_ValidationDormantAndClose(t *testing.T) {
	if _, err := New(nil); err == nil || !strings.Contains(err.Error(), "config is nil") {
		t.Fatalf("nil config error = %v", err)
	}
	if r, err := New(&nacosregv1.Registry{Enable: proto.Bool(false)}); err != nil || r != nil {
		t.Fatalf("disabled New = (%v, %v), want (nil, nil)", r, err)
	}
	if _, err := New(&nacosregv1.Registry{}); err == nil || !strings.Contains(err.Error(), "client is required") {
		t.Fatalf("missing client error = %v", err)
	}

	fake := &fakeNamingClient{}
	borrowed := NewWithClient(fake)
	_ = borrowed.Close(t.Context())
	if fake.closed.Load() != 0 {
		t.Fatalf("borrowed CloseClient calls = %d, want 0", fake.closed.Load())
	}

	owned := NewWithClient(fake)
	owned.ownsClient = true
	_ = owned.Close(t.Context())
	_ = owned.Close(t.Context())
	if fake.closed.Load() != 1 {
		t.Fatalf("owned CloseClient calls = %d, want 1", fake.closed.Load())
	}

	yamlPath := filepath.Join(t.TempDir(), "bootstrap.yaml")
	if err := os.WriteFile(yamlPath, []byte("app:\n  name: svc\n  version: v1\nregistry:\n  nacos:\n    enable: false\n"), 0o600); err != nil {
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

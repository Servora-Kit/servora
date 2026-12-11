package k8s

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	k8sv1 "github.com/Servora-Kit/servora/api/go/servora/infra/k8s/v1"
	k8sregv1 "github.com/Servora-Kit/servora/api/go/servora/registry/k8s/v1"
	"github.com/Servora-Kit/servora/bootstrap"
)

func writeFakeKubeconfig(t *testing.T, serverURL string) string {
	t.Helper()
	content := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- cluster:
    server: %s
  name: fake
contexts:
- context:
    cluster: fake
    user: fake
  name: fake
current-context: fake
users:
- name: fake
  user:
    token: fake-token
`, serverURL)
	p := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func newFakePodAPIServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("watch") == "true" {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"1"},"items":[]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestNewAndDriver_DormantErrorAndActiveLifecycle(t *testing.T) {
	if r, err := New(nil); err != nil || r != nil {
		t.Fatalf("New(nil) = (%v, %v), want (nil, nil)", r, err)
	}
	if r, err := New(&k8sregv1.Registry{Enable: false}); err != nil || r != nil {
		t.Fatalf("New(enable=false) = (%v, %v), want (nil, nil)", r, err)
	}
	if _, err := New(&k8sregv1.Registry{
		Enable: true,
		Client: &k8sv1.Kubernetes{Kubeconfig: filepath.Join(t.TempDir(), "missing")},
	}); err == nil {
		t.Fatal("expected error without panic when kubeconfig is missing")
	}

	fakeAPI := newFakePodAPIServer(t)
	kubeconfig := writeFakeKubeconfig(t, fakeAPI.URL)

	yamlPath := filepath.Join(t.TempDir(), "bootstrap.yaml")
	yamlContent := fmt.Sprintf(`app:
  name: cloudrun.service
  version: v1.0.0
registry:
  k8s:
    enable: true
    client:
      kubeconfig: %q
      namespace: plateau
`, kubeconfig)
	if err := os.WriteFile(yamlPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	rt, err := bootstrap.NewRuntime(yamlPath, bootstrap.WithRegistry(Driver()))
	if err != nil {
		t.Fatalf("NewRuntime(WithRegistry(k8s.Driver())) error = %v", err)
	}
	if rt.Registrar == nil || rt.Discovery == nil {
		t.Fatal("expected non-nil Registrar and Discovery")
	}
	wantHost, _ := os.Hostname()
	if app := rt.NewApp(); app.ID() != wantHost {
		t.Fatalf("app.ID() = %q, want Pod hostname %q", app.ID(), wantHost)
	}
	if err := rt.Close(t.Context()); err != nil {
		t.Fatalf("rt.Close() error = %v", err)
	}
}

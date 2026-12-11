package k8s

import (
	"os"
	"path/filepath"
	"testing"

	k8sv1 "github.com/Servora-Kit/servora/api/go/servora/infra/k8s/v1"
)

const minimalKubeconfig = `apiVersion: v1
kind: Config
clusters:
- cluster:
    server: https://127.0.0.1:6443
    insecure-skip-tls-verify: true
  name: local
contexts:
- context:
    cluster: local
    user: dev
  name: local
current-context: local
users:
- name: dev
  user:
    token: test-token
`

func TestNewClientset_ExplicitAndMissingKubeconfig(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(minimalKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}

	cs, err := NewClientset(&k8sv1.Kubernetes{Kubeconfig: path})
	if err != nil || cs == nil {
		t.Fatalf("NewClientset(valid kubeconfig) = %v, %v", cs, err)
	}

	if _, err := NewClientset(&k8sv1.Kubernetes{Kubeconfig: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("expected error for missing explicit kubeconfig")
	}
}

func TestResolveNamespaceAndPodName(t *testing.T) {
	if got := ResolveNamespace(&k8sv1.Kubernetes{Namespace: " custom-ns "}); got != "custom-ns" {
		t.Fatalf("ResolveNamespace(explicit) = %q, want custom-ns", got)
	}

	t.Setenv("POD_NAMESPACE", "env-ns")
	if got := ResolveNamespace(nil); got != "env-ns" {
		t.Fatalf("ResolveNamespace(nil) = %q, want env-ns", got)
	}

	t.Setenv("POD_NAMESPACE", "")
	if got := GetCurrentNamespace(); got != "default" {
		t.Fatalf("GetCurrentNamespace() = %q, want default", got)
	}

	t.Setenv("HOSTNAME", "pod-xyz")
	if got := GetPodName(); got != "pod-xyz" {
		t.Fatalf("GetPodName() = %q, want pod-xyz", got)
	}

	t.Setenv("HOSTNAME", "")
	wantHost, _ := os.Hostname()
	if got := GetPodName(); got != wantHost {
		t.Fatalf("GetPodName() fallback = %q, want %q", got, wantHost)
	}
}

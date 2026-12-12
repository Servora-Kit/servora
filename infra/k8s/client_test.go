package k8s

import (
	"os"
	"path/filepath"
	"testing"

	k8sv1 "github.com/Servora-Kit/servora/api/go/servora/infra/k8s/v1"
	"k8s.io/client-go/rest"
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

func TestRESTConfigOptionsKubeconfigBytesAndNewOptional(t *testing.T) {
	t.Parallel()

	optClient, err := NewOptional(nil)
	if err != nil || optClient != nil {
		t.Fatalf("NewOptional(nil) = (%v, %v), want (nil, nil)", optClient, err)
	}

	if _, err := RESTConfigFromKubeconfig(nil); err == nil {
		t.Fatal("RESTConfigFromKubeconfig(empty) succeeded, want error")
	}
	if _, err := RESTConfigFromKubeconfig([]byte("not: valid: kubeconfig: [")); err == nil {
		t.Fatal("RESTConfigFromKubeconfig(malformed) succeeded, want error")
	}

	rc, err := RESTConfigFromKubeconfig(
		[]byte(minimalKubeconfig),
		WithQPS(120, 240),
		WithUserAgent(" servora-test/1.0 "),
	)
	if err != nil {
		t.Fatalf("RESTConfigFromKubeconfig: %v", err)
	}
	if rc.QPS != 120 || rc.Burst != 240 || rc.UserAgent != "servora-test/1.0" {
		t.Fatalf("unexpected RESTConfig options: qps=%v burst=%d ua=%q", rc.QPS, rc.Burst, rc.UserAgent)
	}

	base := &rest.Config{Host: "https://127.0.0.1:7443", QPS: 10, Burst: 20}
	injected, err := NewRESTConfig(nil, WithRESTConfig(base), WithQPS(80, 160))
	if err != nil {
		t.Fatalf("NewRESTConfig(WithRESTConfig): %v", err)
	}
	if injected == base || injected.Host != base.Host || injected.QPS != 80 || base.QPS != 10 {
		t.Fatalf("WithRESTConfig did not copy or apply options cleanly: injected=%+v base=%+v", injected, base)
	}

	activeOpt, err := NewOptional(&k8sv1.Kubernetes{}, WithRESTConfig(base))
	if err != nil || activeOpt == nil {
		t.Fatalf("NewOptional(WithRESTConfig) = (%v, %v), want non-nil client", activeOpt, err)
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

package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	bootstrapv1 "github.com/Servora-Kit/servora/api/go/servora/bootstrap/v1"
	k8sregv1 "github.com/Servora-Kit/servora/api/go/servora/registry/k8s/v1"
	corsv1 "github.com/Servora-Kit/servora/api/go/servora/transport/http/cors/v1"
	"github.com/Servora-Kit/servora/config"
	kconfig "github.com/go-kratos/kratos/v3/config"
	klog "github.com/go-kratos/kratos/v3/log"
	kregistry "github.com/go-kratos/kratos/v3/registry"
)

type stubRegistry struct {
	registered []*kregistry.ServiceInstance
}

func (s *stubRegistry) Register(_ context.Context, svc *kregistry.ServiceInstance) error {
	s.registered = append(s.registered, svc)
	return nil
}

func (s *stubRegistry) Deregister(context.Context, *kregistry.ServiceInstance) error { return nil }
func (s *stubRegistry) GetService(context.Context, string) ([]*kregistry.ServiceInstance, error) {
	return nil, nil
}
func (s *stubRegistry) Watch(context.Context, string) (kregistry.Watcher, error) { return nil, nil }

func TestResolveAppIdentity(t *testing.T) {
	t.Run("config values win over defaults", func(t *testing.T) {
		app := &bootstrapv1.App{
			Name:     "custom.service",
			Version:  "v9.9.9",
			Metadata: map[string]string{"zone": "cn-east"},
		}
		if err := resolveAppIdentity(app, "default.service", "v1.0.0"); err != nil {
			t.Fatalf("resolveAppIdentity() error = %v", err)
		}
		if app.Name != "custom.service" || app.Version != "v9.9.9" || app.Metadata["zone"] != "cn-east" {
			t.Fatalf("unexpected app identity: %+v", app)
		}
	})

	t.Run("options fill empty values", func(t *testing.T) {
		app := &bootstrapv1.App{}
		if err := resolveAppIdentity(app, "default.service", "v1.0.0"); err != nil {
			t.Fatalf("resolveAppIdentity() error = %v", err)
		}
		if app.Name != "default.service" || app.Version != "v1.0.0" || app.Metadata == nil {
			t.Fatalf("unexpected app identity: %+v", app)
		}
	})

	t.Run("requires name and version", func(t *testing.T) {
		if err := resolveAppIdentity(&bootstrapv1.App{Version: "v1"}, "", ""); err == nil || err.Error() != "bootstrap: app name is required" {
			t.Fatalf("error = %v, want app name required", err)
		}
		if err := resolveAppIdentity(&bootstrapv1.App{Name: "svc"}, "", ""); err == nil || err.Error() != "bootstrap: app version is required" {
			t.Fatalf("error = %v, want app version required", err)
		}
	})
}

func TestNewRuntime_FlatFieldsIdentityMetricsAndLogger(t *testing.T) {
	configFile := writeBootstrapConfig(t, "app:\n  env: dev\n")
	withHostname(t, "node-a", nil)

	rt, err := NewRuntime(configFile, Name("default.service"), Version("v1.0.0"))
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}
	defer func() { _ = rt.Close(t.Context()) }()

	if rt.App.GetName() != "default.service" || rt.App.GetVersion() != "v1.0.0" {
		t.Fatalf("app = %+v", rt.App)
	}
	if rt.serviceID != "default.service-node-a" {
		t.Fatalf("serviceID = %q, want default.service-node-a", rt.serviceID)
	}
	if rt.Logger == nil || rt.Config == nil || rt.Obs == nil {
		t.Fatalf("expected initialized Logger/Config/Obs, got %+v", rt)
	}
	if rt.Metrics != nil || rt.Registrar != nil || rt.Discovery != nil {
		t.Fatalf("expected nil Metrics/Registrar/Discovery when unconfigured, got %+v", rt)
	}
	if len(rt.cleanups) != 4 {
		t.Fatalf("cleanups = %d, want 4", len(rt.cleanups))
	}

	metricsFile := writeBootstrapConfig(t, "app:\n  name: metrics.service\n  version: v1.0.0\n  env: dev\nobs:\n  metrics:\n    prometheus:\n      enable: true\n")
	withHostname(t, "node-m", nil)
	mtcRT, err := NewRuntime(metricsFile)
	if err != nil {
		t.Fatalf("NewRuntime(metrics) error = %v", err)
	}
	defer func() { _ = mtcRT.Close(t.Context()) }()
	if mtcRT.Metrics == nil || mtcRT.Metrics.Handler == nil {
		t.Fatal("expected Runtime.Metrics with Prometheus handler")
	}
}

func TestNewRuntime_BindsKratosDefaultLoggerAndConfigWins(t *testing.T) {
	old := klog.Default()
	t.Cleanup(func() { klog.SetDefault(old) })

	var buf syncBuffer
	configFile := writeBootstrapConfig(t, "app:\n  name: config.service\n  version: v2.0.0\n  env: dev\n")
	withHostname(t, "node-b", nil)

	rt, err := NewRuntime(
		configFile,
		Name("default.service"),
		Version("v1.0.0"),
		WithLogHandlerFunc(func(_ io.Writer, lvl slog.Level) slog.Handler {
			return slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: lvl})
		}),
	)
	if err != nil {
		t.Fatalf("NewRuntime() error = %v", err)
	}
	defer func() { _ = rt.Close(t.Context()) }()

	if rt.App.GetName() != "config.service" || rt.App.GetVersion() != "v2.0.0" || rt.serviceID != "config.service-node-b" {
		t.Fatalf("unexpected identity: app=%+v serviceID=%q", rt.App, rt.serviceID)
	}
	if klog.Default() != rt.Logger {
		t.Fatal("expected Kratos default logger to be runtime logger")
	}
	rt.NewApp()
	if klog.Default() != rt.Logger {
		t.Fatal("Runtime.NewApp should not rewrite Kratos default logger")
	}
	klog.Info("kratos-default-visible")
	if got := buf.String(); !strings.Contains(got, "kratos-default-visible") || !strings.Contains(got, "service=config.service") {
		t.Fatalf("Kratos default log output = %q", got)
	}
}

func TestNewRuntime_ExplicitDriversFailFastDormantAndLIFO(t *testing.T) {
	const podName = "resourcemanager-service-74bbb8fcdb-r28xd"
	withHostname(t, podName, nil)

	t.Run("unregistered registry driver fails fast", func(t *testing.T) {
		cfgFile := writeBootstrapConfig(t, "app:\n  name: rm.service\n  version: v1.0.0\nregistry:\n  k8s:\n    enable: true\n")
		_, err := NewRuntime(cfgFile)
		if err == nil || !strings.Contains(err.Error(), "registry.k8s is configured") {
			t.Fatalf("expected fail-fast missing registry driver error, got %v", err)
		}
	})

	t.Run("unregistered source driver fails fast", func(t *testing.T) {
		cfgFile := writeBootstrapConfig(t, "app:\n  name: rm.service\n  version: v1.0.0\nsource:\n  nacos:\n    data_id: rm.yaml\n")
		_, err := NewRuntime(cfgFile)
		if err == nil || !strings.Contains(err.Error(), "source.nacos is configured") {
			t.Fatalf("expected fail-fast missing source driver error, got %v", err)
		}
	})

	t.Run("registered driver stays dormant on omitted section or enable false", func(t *testing.T) {
		clientInitialized := false
		k8sDriver := RegistryDriver{
			Name: "k8s",
			Build: func(ctx RegistryContext, val kconfig.Value) (*RegistryInstance, error) {
				c := &k8sregv1.Registry{}
				if err := val.Scan(c); err != nil {
					return nil, err
				}
				if !c.GetEnable() {
					return nil, nil
				}
				clientInitialized = true
				stub := &stubRegistry{}
				return &RegistryInstance{Registrar: stub, Discovery: stub, ServiceID: ctx.Hostname}, nil
			},
		}

		for _, yamlText := range []string{
			"app:\n  name: rm.service\n  version: v1.0.0\n",
			"app:\n  name: rm.service\n  version: v1.0.0\nregistry:\n  k8s:\n    enable: false\n",
		} {
			rt, err := NewRuntime(writeBootstrapConfig(t, yamlText), WithRegistry(k8sDriver))
			if err != nil {
				t.Fatalf("NewRuntime() error = %v", err)
			}
			if clientInitialized || rt.Registrar != nil || rt.Discovery != nil {
				t.Fatalf("expected dormant driver, got initialized=%t reg=%v", clientInitialized, rt.Registrar)
			}
			if rt.serviceID != "rm.service-"+podName {
				t.Fatalf("dormant registry must keep default serviceID, got %q", rt.serviceID)
			}
			_ = rt.Close(t.Context())
		}
	})

	t.Run("active registry overrides ServiceID attaches to NewApp and closes first in LIFO", func(t *testing.T) {
		var closeOrder []string
		stubReg := &stubRegistry{}

		srcDriver := config.SourceDriver{
			Name: "mem",
			Build: func(kconfig.Value) (kconfig.Source, error) {
				return &closableSource{onClose: func() { closeOrder = append(closeOrder, "config-source") }}, nil
			},
		}
		k8sDriver := RegistryDriver{
			Name: "k8s",
			Build: func(ctx RegistryContext, val kconfig.Value) (*RegistryInstance, error) {
				c := &k8sregv1.Registry{}
				if err := val.Scan(c); err != nil {
					return nil, err
				}
				if !c.GetEnable() {
					return nil, nil
				}
				return &RegistryInstance{
					Registrar: stubReg,
					Discovery: stubReg,
					ServiceID: ctx.Hostname,
					Close: func(context.Context) error {
						closeOrder = append(closeOrder, "registry")
						return nil
					},
				}, nil
			},
		}

		cfgFile := writeBootstrapConfig(t, "app:\n  name: resourcemanager.service\n  version: v1.0.0\nsource:\n  mem: {}\nregistry:\n  k8s:\n    enable: true\n")
		rt, err := NewRuntime(cfgFile, WithConfigSource(srcDriver), WithRegistry(k8sDriver))
		if err != nil {
			t.Fatalf("NewRuntime() error = %v", err)
		}
		if rt.serviceID != podName {
			t.Fatalf("serviceID = %q, want Pod hostname %q", rt.serviceID, podName)
		}
		if rt.Registrar != stubReg || rt.Discovery != stubReg {
			t.Fatal("expected Registrar and Discovery to be populated on Runtime")
		}

		app := rt.NewApp()
		if app.ID() != podName {
			t.Fatalf("app.ID() = %q, want %q", app.ID(), podName)
		}

		if err := rt.Close(t.Context()); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		if len(closeOrder) != 2 || closeOrder[0] != "registry" || closeOrder[1] != "config-source" {
			t.Fatalf("closeOrder = %v, want [registry config-source]", closeOrder)
		}
	})
}

func TestBootstrapScan_ValidationAndDelegation(t *testing.T) {
	if err := Scan(nil); err == nil || !strings.Contains(err.Error(), "nil runtime") {
		t.Fatalf("nil runtime error = %v", err)
	}
	if err := Scan(&Runtime{}); err == nil || !strings.Contains(err.Error(), "nil config") {
		t.Fatalf("nil config error = %v", err)
	}

	withHostname(t, "node-s", nil)
	rt, err := NewRuntime(writeBootstrapConfig(t, "app:\n  name: svc\n  version: v1\ncors:\n  enable: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close(t.Context()) }()

	cors := &corsv1.CORS{}
	if err := Scan(rt, cors); err != nil {
		t.Fatalf("Scan() error = %v", err)
	}
	if !cors.GetEnable() || cors.GetMaxAge() == nil {
		t.Fatalf("expected CORS section to load and Apply defaults: %+v", cors)
	}
}

func TestNewRuntime_EnvPrefixAndHostnameErrors(t *testing.T) {
	if _, err := NewRuntime("does-not-matter.yaml", WithEnvPrefix()); err == nil || err.Error() != "bootstrap: WithEnvPrefix requires Name option" {
		t.Fatalf("error = %v, want WithEnvPrefix requires Name option", err)
	}

	want := errors.New("boom")
	withHostname(t, "", want)
	_, err := NewRuntime(writeBootstrapConfig(t, "app:\n  name: svc.service\n  version: v1\n"))
	if !errors.Is(err, want) || err.Error() != "bootstrap: hostname: boom" {
		t.Fatalf("error = %v, want bootstrap: hostname: boom", err)
	}
}

type closableSource struct {
	onClose func()
}

func (s *closableSource) Load() ([]*kconfig.KeyValue, error) { return nil, nil }
func (s *closableSource) Watch() (kconfig.Watcher, error) {
	return idleWatcher{ch: make(chan struct{})}, nil
}
func (s *closableSource) Close() error {
	if s.onClose != nil {
		s.onClose()
	}
	return nil
}

type idleWatcher struct{ ch chan struct{} }

func (w idleWatcher) Next() ([]*kconfig.KeyValue, error) {
	<-w.ch
	return nil, errors.New("stopped")
}
func (w idleWatcher) Stop() error {
	select {
	case <-w.ch:
	default:
		close(w.ch)
	}
	return nil
}

func writeBootstrapConfig(t *testing.T, content string) string {
	t.Helper()
	configFile := filepath.Join(t.TempDir(), "bootstrap.yaml")
	if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	return configFile
}

func withHostname(t *testing.T, hostname string, err error) {
	t.Helper()
	old := hostnameFn
	hostnameFn = func() (string, error) { return hostname, err }
	t.Cleanup(func() { hostnameFn = old })
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

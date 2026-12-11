package http

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
	apidocsv1 "github.com/Servora-Kit/servora/api/go/servora/transport/http/apidocs/v1"
	corsv1 "github.com/Servora-Kit/servora/api/go/servora/transport/http/cors/v1"
	serverv1 "github.com/Servora-Kit/servora/api/go/servora/transport/server/v1"
	svrconfig "github.com/Servora-Kit/servora/config"
	"github.com/Servora-Kit/servora/obs/metrics"
	"github.com/Servora-Kit/servora/transport/server/http/health"
	"github.com/go-kratos/kratos/v3/encoding"
	"github.com/go-kratos/kratos/v3/middleware/recovery"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func mustServer(t *testing.T, opts ...ServerOption) *khttp.Server {
	t.Helper()
	srv, err := NewServer(opts...)
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	return srv
}

func TestJSONAndProtoJSONCodecs(t *testing.T) {
	_ = mustServer(t)
	codec := encoding.GetCodec("json")
	if codec == nil {
		t.Fatal("expected json codec to be registered")
	}

	const maxInt64 = int64(9223372036854775807)
	encoded, err := codec.Marshal(wrapperspb.Int64(maxInt64))
	if err != nil || string(encoded) != `"9223372036854775807"` {
		t.Fatalf("marshal int64 wrapper = %s, %v", encoded, err)
	}

	var decoded wrapperspb.Int64Value
	if err := codec.Unmarshal(encoded, &decoded); err != nil || decoded.Value != maxInt64 {
		t.Fatalf("unmarshal int64 wrapper = %d, %v", decoded.Value, err)
	}

	type payload struct {
		DisplayName string `json:"display_name"`
		Count       int    `json:"count"`
	}
	raw, err := codec.Marshal(payload{DisplayName: "Ada", Count: 7})
	if err != nil || string(raw) != `{"display_name":"Ada","count":7}` {
		t.Fatalf("marshal standard JSON = %s, %v", raw, err)
	}

	if encoding.GetCodec("protojson") == nil {
		t.Fatal("expected protojson codec to be registered")
	}
}

func TestNewServer_OptionsMetricsHealthAndAdvertise(t *testing.T) {
	meter := noop.NewMeterProvider().Meter("test")
	reqCounter, _ := meter.Int64Counter("req")
	secHist, _ := meter.Float64Histogram("sec")
	mtc := &metrics.Metrics{
		ServerRequests: reqCounter,
		ServerSeconds:  secHist,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("metrics-ok"))
		}),
	}

	callCount := 0
	srv := mustServer(t,
		WithConfig(&serverv1.Server_HTTP{
			Listen:    &serverv1.Server_Listen{Addr: proto.String("0.0.0.0:0")},
			Advertise: &serverv1.Server_Advertise{Host: "host.docker.internal"},
		}),
		WithObservability(&obsv1.Observability{Trace: &obsv1.Trace{Enable: true}}, mtc, nil),
		WithoutRateLimit(),
		WithMiddleware(recovery.Recovery()),
		WithCORS(&corsv1.CORS{Enable: true, AllowedOrigins: []string{"*"}}),
		WithHealthCheck(health.NewHandler()),
		WithServices(func(*khttp.Server) { callCount++ }),
	)
	if callCount != 1 {
		t.Fatalf("registrar callCount = %d, want 1", callCount)
	}

	ep, err := srv.Endpoint()
	if err != nil || ep.Host != "host.docker.internal:0" || ep.Scheme != "http" {
		t.Fatalf("Endpoint = %v, %v", ep, err)
	}

	for path, wantBody := range map[string]string{
		"/metrics": "metrics-ok",
		"/healthz": `"alive"`,
		"/readyz":  `"ready"`,
	} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), wantBody) {
			t.Fatalf("GET %s = %d %q", path, w.Code, w.Body.String())
		}
	}
}

func TestNewServer_APIDocsAndConfigurationErrors(t *testing.T) {
	document := []byte("openapi: 3.1.0\ninfo: {title: Orders, version: '1'}\npaths: {}\n")
	srv := mustServer(t,
		WithConfig(&serverv1.Server_HTTP{ApiDocs: &apidocsv1.APIDocs{
			Enable:    true,
			BasePath:  proto.String("/api-docs"),
			Documents: []*apidocsv1.Document{{Source: &apidocsv1.Document_Data{Data: document}}},
		}}),
		WithServices(func(s *khttp.Server) {
			s.HandleFunc("/api-docs-other", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("business"))
			})
		}),
	)

	for _, tc := range []struct {
		path   string
		status int
		body   string
	}{
		{"/api-docs/", http.StatusOK, ""},
		{"/api-docs/openapi.yaml", http.StatusOK, string(document)},
		{"/api-docs/missing", http.StatusNotFound, ""},
		{"/api-docs-other", http.StatusOK, "business"},
	} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != tc.status || (tc.body != "" && w.Body.String() != tc.body) {
			t.Fatalf("%s = %d %q, want %d %q", tc.path, w.Code, w.Body.String(), tc.status, tc.body)
		}
	}

	missingFile := filepath.Join(t.TempDir(), "missing.yaml")
	_, err := NewServer(WithConfig(&serverv1.Server_HTTP{
		ApiDocs: &apidocsv1.APIDocs{Enable: true, Path: proto.String(missingFile)},
	}))
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "server.http.api_docs") {
		t.Fatalf("expected api_docs error without panic, got %v", err)
	}

	if _, err := NewServer(WithConfig(&serverv1.Server_HTTP{
		Tls: &tlspb.TLS{Enable: true, CertPath: "/missing.pem", KeyPath: "/missing.key"},
	})); err == nil {
		t.Fatal("expected invalid TLS config error")
	}
}

func TestNewServer_APIDocsBootstrapConfiguration(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		name, docs string
		enabled    bool
	}{
		{"dev does not imply enabled", "", false},
		{"explicitly disabled", "    api_docs:\n      enable: false\n      path: missing.yaml\n", false},
		{"enabled with explicit false sidebar", "    api_docs:\n      enable: true\n      scalar:\n        show_sidebar: false\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "bootstrap.yaml")
			data := fmt.Sprintf("app:\n  env: dev\nserver:\n  http:\n    listen:\n      addr: '127.0.0.1:0'\n%s", tc.docs)
			if err := os.WriteFile(configPath, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := svrconfig.Load(configPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cfg.Close() })
			serverCfg := &serverv1.Server{}
			if err := svrconfig.Scan(cfg, serverCfg); err != nil {
				t.Fatal(err)
			}
			document := []byte("openapi: 3.1.0\ninfo: {title: Generated config, version: '1'}\npaths: {}\n")
			if tc.enabled {
				if err := os.MkdirAll("api/internal/assets", 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile("api/internal/assets/openapi.yaml", document, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			srv := mustServer(t, WithConfig(serverCfg.GetHttp()))
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/docs/openapi.yaml", nil))
			if tc.enabled && (w.Code != http.StatusOK || w.Body.String() != string(document)) {
				t.Fatalf("configured document = %d %q", w.Code, w.Body.String())
			}
			if !tc.enabled && w.Code != http.StatusNotFound {
				t.Fatalf("disabled docs = %d", w.Code)
			}
		})
	}
}

func TestNewServer_WithAPIDocsData(t *testing.T) {
	embedded := []byte("openapi: 3.1.0\ninfo: {title: Embedded, version: '1'}\npaths: {}\n")
	override := []byte("openapi: 3.1.0\ninfo: {title: Override, version: '2'}\npaths: {}\n")

	t.Run("uses embedded bytes after config.Scan default Apply", func(t *testing.T) {
		t.Chdir(t.TempDir())
		configPath := filepath.Join(t.TempDir(), "bootstrap.yaml")
		data := "app:\n  env: prod\nserver:\n  http:\n    listen:\n      addr: '127.0.0.1:0'\n    api_docs:\n      enable: true\n"
		if err := os.WriteFile(configPath, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := svrconfig.Load(configPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cfg.Close() })
		serverCfg := &serverv1.Server{}
		if err := svrconfig.Scan(cfg, serverCfg); err != nil {
			t.Fatal(err)
		}

		srv := mustServer(t, WithConfig(serverCfg.GetHttp()), WithAPIDocsData(embedded))
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/docs/openapi.yaml", nil))
		if w.Code != http.StatusOK || w.Body.String() != string(embedded) {
			t.Fatalf("GET /docs/openapi.yaml = %d %q, want %q", w.Code, w.Body.String(), embedded)
		}
		if len(serverCfg.GetHttp().GetApiDocs().GetDocuments()) != 0 {
			t.Fatalf("caller config mutated: documents=%v", serverCfg.GetHttp().GetApiDocs().GetDocuments())
		}
	})

	t.Run("disabled config ignores embedded bytes", func(t *testing.T) {
		srv := mustServer(t,
			WithConfig(&serverv1.Server_HTTP{ApiDocs: &apidocsv1.APIDocs{Enable: false}}),
			WithAPIDocsData(embedded),
		)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/docs/openapi.yaml", nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("GET /docs/openapi.yaml = %d, want 404", w.Code)
		}
	})

	t.Run("explicit custom path overrides embedded bytes", func(t *testing.T) {
		customPath := filepath.Join(t.TempDir(), "custom.yaml")
		if err := os.WriteFile(customPath, override, 0o600); err != nil {
			t.Fatal(err)
		}
		srv := mustServer(t,
			WithConfig(&serverv1.Server_HTTP{ApiDocs: &apidocsv1.APIDocs{Enable: true, Path: proto.String(customPath)}}),
			WithAPIDocsData(embedded),
		)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/docs/openapi.yaml", nil))
		if w.Code != http.StatusOK || w.Body.String() != string(override) {
			t.Fatalf("GET /docs/openapi.yaml = %d %q, want %q", w.Code, w.Body.String(), override)
		}
	})

	t.Run("explicit documents overrides embedded bytes", func(t *testing.T) {
		srv := mustServer(t,
			WithConfig(&serverv1.Server_HTTP{ApiDocs: &apidocsv1.APIDocs{
				Enable:    true,
				Documents: []*apidocsv1.Document{{Source: &apidocsv1.Document_Data{Data: override}}},
			}}),
			WithAPIDocsData(embedded),
		)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/docs/openapi.yaml", nil))
		if w.Code != http.StatusOK || w.Body.String() != string(override) {
			t.Fatalf("GET /docs/openapi.yaml = %d %q, want %q", w.Code, w.Body.String(), override)
		}
	})

	t.Run("empty embedded bytes falls back to configured path", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.yaml")
		_, err := NewServer(
			WithConfig(&serverv1.Server_HTTP{ApiDocs: &apidocsv1.APIDocs{Enable: true, Path: proto.String(missing)}}),
			WithAPIDocsData(nil),
		)
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected os.ErrNotExist, got %v", err)
		}
	})
}

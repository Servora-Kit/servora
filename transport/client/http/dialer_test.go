package http_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	corev1 "github.com/Servora-Kit/servora/api/gen/go/servora/core/v1"
	tlspb "github.com/Servora-Kit/servora/api/gen/go/servora/security/tls/v1"
	clhttp "github.com/Servora-Kit/servora/transport/client/http"
)

func TestDialer_ReusesSharedClientAndClosesIdempotently(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	dialer, cleanup, err := clhttp.NewDialer(
		clhttp.WithConfig(&corev1.Data_Client{
			Services: []*corev1.Data_Client_Service{
				{
					Name: "worker.service",
					Endpoints: []*corev1.Data_Client_Endpoint{
						{Protocol: "http", Endpoint: srv.URL},
					},
				},
			},
		}),
		clhttp.WithoutCircuitBreaker(),
	)
	if err != nil {
		t.Fatalf("NewDialer: %v", err)
	}
	defer cleanup()

	shortCtx, cancel := context.WithCancel(t.Context())
	c1, err := dialer.Dial(shortCtx, " worker.service ")
	if err != nil {
		t.Fatalf("first Dial: %v", err)
	}
	// 首次调用的短生命周期 ctx 取消后，不影响共享客户端继续服务后续请求。
	cancel()

	c2, err := dialer.Dial(t.Context(), "worker.service")
	if err != nil {
		t.Fatalf("second Dial: %v", err)
	}
	if c1 != c2 {
		t.Fatal("expected shared *khttp.Client for identical target")
	}

	var out map[string]bool
	if err := c2.Invoke(t.Context(), http.MethodGet, "/ping", nil, &out); err != nil || !out["ok"] {
		t.Fatalf("Invoke = %v, %v", out, err)
	}

	direct, err := dialer.Dial(t.Context(), srv.URL)
	if err != nil || direct == c1 {
		t.Fatalf("direct target = %v, %v (expected distinct client)", direct, err)
	}

	if err := dialer.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := dialer.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := dialer.Dial(t.Context(), "worker.service"); !errors.Is(err, clhttp.ErrClosed) {
		t.Fatalf("Dial after Close = %v, want ErrClosed", err)
	}
}

func TestDialer_ValidationAndTLSError(t *testing.T) {
	if _, _, err := clhttp.NewDialer(clhttp.WithConfig(&corev1.Data_Client{
		Services: []*corev1.Data_Client_Service{{Name: " "}},
	})); err == nil {
		t.Fatal("expected invalid config error")
	}

	dialer, cleanup, err := clhttp.NewDialer(clhttp.WithConfig(&corev1.Data_Client{
		Services: []*corev1.Data_Client_Service{
			{
				Name: "bad-tls",
				Endpoints: []*corev1.Data_Client_Endpoint{
					{
						Protocol: "http",
						Endpoint: "https://127.0.0.1:18443",
						Tls:      &tlspb.TLS{Enable: true, CertPath: "/missing.pem"},
					},
				},
			},
		},
	}))
	if err != nil {
		t.Fatalf("NewDialer: %v", err)
	}
	defer cleanup()

	if _, err := dialer.Dial(t.Context(), ""); err == nil {
		t.Fatal("expected empty target error")
	}
	if _, err := dialer.Dial(t.Context(), "bad-tls"); err == nil {
		t.Fatal("expected invalid TLS config error")
	}
}

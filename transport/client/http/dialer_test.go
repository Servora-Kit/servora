package http_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
	clientv1 "github.com/Servora-Kit/servora/api/go/servora/transport/client/v1"
	clhttp "github.com/Servora-Kit/servora/transport/client/http"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	"google.golang.org/protobuf/types/known/durationpb"
)

func TestDialer_ReusesSharedClientAndClosesIdempotently(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	dialer, cleanup, err := clhttp.NewDialer(
		clhttp.WithConfig(&clientv1.Client{
			Services: []*clientv1.Client_Service{
				{
					Name: "worker.service",
					Endpoints: []*clientv1.Client_Endpoint{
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
	if _, _, err := clhttp.NewDialer(clhttp.WithConfig(&clientv1.Client{
		Services: []*clientv1.Client_Service{{Name: " "}},
	})); err == nil {
		t.Fatal("expected invalid config error")
	}

	dialer, cleanup, err := clhttp.NewDialer(clhttp.WithConfig(&clientv1.Client{
		Services: []*clientv1.Client_Service{
			{
				Name: "bad-tls",
				Endpoints: []*clientv1.Client_Endpoint{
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

func TestDialer_InvokeStreamMiddlewareLongStreamAndHeaderTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer stream-token" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"missing token"}`))
			return
		}
		switch r.URL.Path {
		case "/stream":
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			for i := range 3 {
				_, _ = fmt.Fprintf(w, "line-%d\n", i)
				if flusher != nil {
					flusher.Flush()
				}
				time.Sleep(60 * time.Millisecond)
			}
		case "/slow-header":
			time.Sleep(180 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		case "/bad-request":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message":"container waiting to start"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	authMW := func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			if tr, ok := transport.FromClientContext(ctx); ok {
				tr.RequestHeader().Set("Authorization", "Bearer stream-token")
			}
			return next(ctx, req)
		}
	}

	dialer, cleanup, err := clhttp.NewDialer(
		clhttp.WithConfig(&clientv1.Client{
			Services: []*clientv1.Client_Service{{
				Name: "stream.service",
				Endpoints: []*clientv1.Client_Endpoint{{
					Protocol: "http",
					Endpoint: srv.URL,
					Timeout:  durationpb.New(80 * time.Millisecond),
				}},
			}},
		}),
		clhttp.WithoutCircuitBreaker(),
		clhttp.WithMiddleware(authMW),
	)
	if err != nil {
		t.Fatalf("NewDialer: %v", err)
	}
	defer cleanup()

	// 1. Streaming response outlives the 80ms ResponseHeaderTimeout once headers arrive promptly.
	var lines []string
	err = dialer.InvokeStream(t.Context(), "stream.service", http.MethodGet, "/stream", nil, func(_ context.Context, body io.Reader) error {
		sc := bufio.NewScanner(body)
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		return sc.Err()
	})
	if err != nil {
		t.Fatalf("InvokeStream(/stream): %v", err)
	}
	if strings.Join(lines, ",") != "line-0,line-1,line-2" {
		t.Fatalf("lines = %v, want [line-0 line-1 line-2]", lines)
	}

	// 2. Non-2xx status is decoded via DefaultErrorDecoder without invoking consume.
	called := false
	err = dialer.InvokeStream(t.Context(), "stream.service", http.MethodGet, "/bad-request", nil, func(_ context.Context, _ io.Reader) error {
		called = true
		return nil
	})
	if called {
		t.Fatal("consume should not be called on non-2xx status")
	}
	var se *kerrors.Error
	if !errors.As(err, &se) || se.Code != http.StatusBadRequest || se.Message != "container waiting to start" {
		t.Fatalf("InvokeStream(/bad-request) err = %v, want 400 container waiting to start", err)
	}

	// 3. Hung response headers exceeding ResponseHeaderTimeout fail promptly.
	err = dialer.InvokeStream(t.Context(), "stream.service", http.MethodGet, "/slow-header", nil, func(_ context.Context, _ io.Reader) error {
		return nil
	})
	if err == nil {
		t.Fatal("expected ResponseHeaderTimeout error on /slow-header")
	}
}

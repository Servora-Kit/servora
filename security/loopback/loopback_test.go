package loopback_test

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/Servora-Kit/servora/security/loopback"
)

func TestIsLoopbackHost(t *testing.T) {
	t.Parallel()

	for _, host := range []string{
		"127.0.0.1",
		"127.255.0.1",
		"::1",
		"::ffff:127.0.0.1",
		"localhost",
		"LOCALHOST",
		"id.servora.localhost",
		"ADMIN.Servora.LocalHost",
		"  localhost  ",
	} {
		if !loopback.IsLoopbackHost(host) {
			t.Errorf("IsLoopbackHost(%q) = false, want true", host)
		}
	}

	for _, host := range []string{
		"",
		"   ",
		".localhost",
		".id.servora.localhost",
		"a..localhost",
		"localhost.evil.com",
		"notlocalhost",
		"192.168.1.1",
		"10.0.0.1",
		"2001:db8::1",
	} {
		if loopback.IsLoopbackHost(host) {
			t.Errorf("IsLoopbackHost(%q) = true, want false", host)
		}
	}
}

func TestIsInternalServiceHost(t *testing.T) {
	t.Parallel()

	for _, host := range []string{
		"identity-service",
		"openfga",
		"identity-service.servora.svc",
		"identity-service.servora.svc.cluster.local",
		"svc-1.svc",
	} {
		if !loopback.IsInternalServiceHost(host) {
			t.Errorf("IsInternalServiceHost(%q) = false, want true", host)
		}
	}

	for _, host := range []string{
		"",
		"localhost",
		"127.0.0.1",
		"::1",
		"id.servora.localhost",
		"auth.example.com",
		"-bad",
		"bad-",
		"a.b.c.svc",
		".svc",
		"bad_name",
	} {
		if loopback.IsInternalServiceHost(host) {
			t.Errorf("IsInternalServiceHost(%q) = true, want false", host)
		}
	}
}

func TestNewHTTPClientDialsSubdomainLocalhostAndPreservesHost(t *testing.T) {
	var gotHost string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}

	client := loopback.NewHTTPClient(2 * time.Second)
	targetHost := "id.servora.localhost:" + port
	resp, err := client.Get("http://" + targetHost + "/ping")
	if err != nil {
		t.Fatalf("Get(%s): %v", targetHost, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if gotHost != targetHost {
		t.Fatalf("Host header = %q, want %q", gotHost, targetHost)
	}

	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.Proxy == nil {
		t.Fatalf("unexpected transport type %T", client.Transport)
	}
	proxyURL, err := transport.Proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: "id.servora.localhost:8443"}})
	if err != nil || proxyURL != nil {
		t.Fatalf("Proxy for *.localhost = (%v, %v), want (nil, nil)", proxyURL, err)
	}
}

func TestNewDialContextIPv6FallbackAndLiteralPreservation(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	defer func() { _ = ln.Close() }()

	accepted := make(chan struct{}, 2)
	go func() {
		for range 2 {
			conn, acceptErr := ln.Accept()
			if acceptErr == nil {
				_ = conn.Close()
				accepted <- struct{}{}
			}
		}
	}()

	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}

	dial := loopback.NewDialContext(nil)

	conn, err := dial(t.Context(), "tcp", net.JoinHostPort("id.servora.localhost", port))
	if err != nil {
		t.Fatalf("dial IPv6 loopback via *.localhost: %v", err)
	}
	_ = conn.Close()

	connLit, err := dial(t.Context(), "tcp", net.JoinHostPort("::1", port))
	if err != nil {
		t.Fatalf("dial IPv6 loopback literal: %v", err)
	}
	_ = connLit.Close()

	for range 2 {
		select {
		case <-accepted:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for IPv6 loopback listener accept")
		}
	}
}

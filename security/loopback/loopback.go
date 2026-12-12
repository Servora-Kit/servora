// Package loopback provides RFC 6761 localhost and cluster-internal DNS
// classification plus direct-to-loopback HTTP dialing helpers.
package loopback

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var defaultTransport = func() *http.Transport {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = func(req *http.Request) (*url.URL, error) {
		if IsLoopbackHost(req.URL.Hostname()) {
			return nil, nil
		}
		return http.ProxyFromEnvironment(req)
	}
	base.DialContext = NewDialContext(nil)
	return base
}()

// IsLoopbackHost reports whether host is an IP loopback literal (127.0.0.0/8 or ::1)
// or an RFC 6761 localhost name ("localhost" or non-empty "*.localhost").
func IsLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" {
		return false
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.Unmap().IsLoopback()
	}
	h = strings.ToLower(h)
	return h == "localhost" || (strings.HasSuffix(h, ".localhost") && !strings.HasPrefix(h, ".") && !strings.Contains(h, ".."))
}

// IsInternalServiceHost reports whether host is a Kubernetes cluster-internal
// Service DNS name (single-label RFC 1123 service name such as "identity-service",
// or "*.svc" / "*.svc.cluster.local"). Do NOT use this on user-supplied URLs.
func IsInternalServiceHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "localhost" {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return false
	}
	if !strings.Contains(h, ".") {
		return isValidDNSLabel(h)
	}
	var prefix string
	switch {
	case strings.HasSuffix(h, ".svc.cluster.local"):
		prefix = strings.TrimSuffix(h, ".svc.cluster.local")
	case strings.HasSuffix(h, ".svc"):
		prefix = strings.TrimSuffix(h, ".svc")
	default:
		return false
	}
	parts := strings.Split(prefix, ".")
	if len(parts) == 0 || len(parts) > 2 {
		return false
	}
	for _, p := range parts {
		if !isValidDNSLabel(p) {
			return false
		}
	}
	return true
}

func isValidDNSLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for i := range len(label) {
		ch := label[i]
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '-' {
			return false
		}
	}
	return true
}

// NewDialContext wraps dialer so RFC 6761 localhost names ("localhost" and "*.localhost")
// dial loopback directly without external DNS lookup, preserving HTTP Host headers and TLS SNI.
func NewDialContext(dialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if dialer == nil {
		dialer = &net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil || !IsLoopbackHost(host) {
			return dialer.DialContext(ctx, network, addr)
		}
		if _, parseErr := netip.ParseAddr(strings.TrimSpace(host)); parseErr == nil {
			return dialer.DialContext(ctx, network, addr)
		}
		if strings.HasSuffix(network, "6") {
			return dialer.DialContext(ctx, network, net.JoinHostPort("::1", port))
		}
		conn, firstErr := dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
		if firstErr == nil || strings.HasSuffix(network, "4") || ctx.Err() != nil {
			return conn, firstErr
		}
		if conn6, err6 := dialer.DialContext(ctx, network, net.JoinHostPort("::1", port)); err6 == nil {
			return conn6, nil
		}
		return nil, firstErr
	}
}

// NewHTTPClient returns an HTTP client backed by a shared transport cloned from
// http.DefaultTransport that resolves RFC 6761 localhost names directly to loopback
// and bypasses environment HTTP proxies for loopback hosts.
func NewHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: defaultTransport,
	}
}

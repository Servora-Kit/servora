package cors_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	corsv1 "github.com/Servora-Kit/servora/api/gen/go/servora/transport/http/cors/v1"
	"github.com/Servora-Kit/servora/transport/server/http/internal/cors"
	"google.golang.org/protobuf/types/known/durationpb"
)

func TestMiddleware_DisabledReturnsNil(t *testing.T) {
	if cors.Middleware(nil) != nil {
		t.Fatal("expected nil middleware for nil config")
	}
	if cors.Middleware(&corsv1.CORS{Enable: false}) != nil {
		t.Fatal("expected nil middleware for disabled config")
	}
}

func TestMiddleware_DefaultsAndPreflight(t *testing.T) {
	for name, cfg := range map[string]*corsv1.CORS{
		"omitted": {Enable: true},
		"empty":   {Enable: true, AllowedOrigins: []string{}, AllowedMethods: []string{}, AllowedHeaders: []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			mw := cors.Middleware(cfg)
			if mw == nil {
				t.Fatal("expected non-nil middleware")
			}
			w := httptest.NewRecorder()
			h := mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Fatal("preflight must not call next handler")
			}))
			req := httptest.NewRequest(http.MethodOptions, "/", nil)
			req.Header.Set("Origin", "https://example.com")
			h.ServeHTTP(w, req)

			if w.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204", w.Code)
			}
			if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://example.com" {
				t.Fatalf("origin = %q", got)
			}
			if got := w.Header().Get("Access-Control-Allow-Methods"); got != "GET, POST, PUT, DELETE, OPTIONS" {
				t.Fatalf("methods = %q", got)
			}
			if got := w.Header().Get("Access-Control-Allow-Headers"); got != "Origin, Content-Type, Accept, Authorization" {
				t.Fatalf("headers = %q", got)
			}
		})
	}
}

func TestMiddleware_OriginMatchingAndHeaders(t *testing.T) {
	mw := cors.Middleware(&corsv1.CORS{
		Enable:           true,
		AllowedOrigins:   []string{"https://allowed.com", "*.sub.example.com"},
		AllowedMethods:   []string{"GET", "POST"},
		AllowedHeaders:   []string{"Content-Type"},
		ExposedHeaders:   []string{"X-Request-Id"},
		AllowCredentials: true,
		MaxAge:           durationpb.New(time.Hour),
	})
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	cases := []struct {
		name       string
		origin     string
		wantOrigin string
	}{
		{"exact allowed", "https://allowed.com", "https://allowed.com"},
		{"single-level wildcard", "https://api.sub.example.com", "https://api.sub.example.com"},
		{"multi-level wildcard rejected", "https://a.b.sub.example.com", ""},
		{"disallowed origin", "https://evil.com", ""},
		{"missing origin", "", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/items", nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if got := w.Header().Get("Access-Control-Allow-Origin"); got != tc.wantOrigin {
				t.Fatalf("Allow-Origin = %q, want %q", got, tc.wantOrigin)
			}
			if w.Header().Get("Access-Control-Allow-Credentials") != "true" {
				t.Fatal("expected Allow-Credentials=true")
			}
			if w.Header().Get("Access-Control-Expose-Headers") != "X-Request-Id" {
				t.Fatal("expected Expose-Headers=X-Request-Id")
			}
			if w.Header().Get("Access-Control-Max-Age") != "3600" {
				t.Fatalf("Max-Age = %q, want 3600", w.Header().Get("Access-Control-Max-Age"))
			}
		})
	}
}

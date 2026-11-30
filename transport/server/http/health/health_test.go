package health

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type pingerFunc func(context.Context) error

func (f pingerFunc) Ping(ctx context.Context) error { return f(ctx) }

func parseJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}
	return result
}

func TestLivenessHandler_AlwaysReturns200(t *testing.T) {
	h := NewHandler(PingChecker("db", pingerFunc(func(context.Context) error {
		return errors.New("down")
	})))
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()

	h.LivenessHandler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	result := parseJSON(t, w.Body.Bytes())
	if result["status"] != "alive" {
		t.Fatalf("expected status=alive, got %v", result["status"])
	}
}

func TestReadinessHandler_CheckersAndEmptyState(t *testing.T) {
	empty := NewHandler()
	w := httptest.NewRecorder()
	empty.ReadinessHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with no checkers, got %d", w.Code)
	}

	healthy := NewHandler(PingChecker("redis", pingerFunc(func(context.Context) error { return nil })))
	w = httptest.NewRecorder()
	healthy.ReadinessHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for healthy checker, got %d", w.Code)
	}

	unhealthy := NewHandler(PingChecker("db", pingerFunc(func(context.Context) error { return errors.New("conn refused") })))
	w = httptest.NewRecorder()
	unhealthy.ReadinessHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for unhealthy checker, got %d", w.Code)
	}
}

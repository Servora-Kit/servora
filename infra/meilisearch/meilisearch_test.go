package meilisearch

import (
	"net/http"
	"net/http/httptest"
	"testing"

	meilisearchpb "github.com/Servora-Kit/servora/api/go/servora/infra/meilisearch/v1"
)

func TestNewOptional(t *testing.T) {
	client, cleanup, err := NewOptional(nil)
	if err != nil || client != nil || cleanup == nil {
		t.Fatalf("nil config got (client=%v, hasCleanup=%v, err=%v), want (nil, true, nil)", client, cleanup != nil, err)
	}
	cleanup()

	client, cleanup, err = NewOptional(&meilisearchpb.Meilisearch{})
	if err != nil || client != nil || cleanup == nil {
		t.Fatalf("empty host got (client=%v, hasCleanup=%v, err=%v), want (nil, true, nil)", client, cleanup != nil, err)
	}
	cleanup()

	if _, _, err := New(&meilisearchpb.Meilisearch{}); err == nil {
		t.Fatal("New with empty host succeeded, want error")
	}

	if _, _, err := New(&meilisearchpb.Meilisearch{Host: "http://user:pass@localhost:7700"}); err == nil {
		t.Fatal("host with userinfo succeeded, want error")
	}
}

func TestRedirectBlockedWithAPIKey(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"available"}`))
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/health", http.StatusFound)
	}))
	defer redirector.Close()

	client, cleanup, err := New(&meilisearchpb.Meilisearch{
		Host:   redirector.URL,
		ApiKey: "secret-master-key",
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer cleanup()

	if _, err := client.Health(t.Context()); err == nil {
		t.Fatal("Health across redirect succeeded with api_key set, want redirect blocked error")
	}
}

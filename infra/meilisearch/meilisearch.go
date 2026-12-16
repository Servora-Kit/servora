// Package meilisearch maps Servora configuration to the official Meilisearch SDK client.
package meilisearch

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	meilisearchpb "github.com/Servora-Kit/servora/api/go/servora/infra/meilisearch/v1"
	meilisdk "github.com/meilisearch/meilisearch-go"
	"google.golang.org/protobuf/proto"
)

// NewOptional constructs an optional Meilisearch ServiceManager from generated Servora config.
//
// Return semantics:
//   - (nil, noop, nil) — Meilisearch is not configured (config nil or empty host).
//   - (nil, nil, err) — invalid configuration.
//   - (client, cleanup, nil) — constructed successfully; caller invokes cleanup on shutdown.
func NewOptional(cfg *meilisearchpb.Meilisearch) (meilisdk.ServiceManager, func(), error) {
	if cfg == nil || strings.TrimSpace(cfg.GetHost()) == "" {
		return nil, func() {}, nil
	}

	config := proto.Clone(cfg).(*meilisearchpb.Meilisearch)
	if err := config.Apply(); err != nil {
		return nil, nil, fmt.Errorf("meilisearch: config: %w", err)
	}

	host := strings.TrimSpace(config.GetHost())
	endpoint, err := url.ParseRequestURI(host)
	if err != nil || endpoint.User != nil || endpoint.Hostname() == "" ||
		(!strings.EqualFold(endpoint.Scheme, "http") && !strings.EqualFold(endpoint.Scheme, "https")) {
		return nil, nil, fmt.Errorf("meilisearch: invalid host %q", host)
	}

	timeout := config.GetTimeout().AsDuration()
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	httpClient := &http.Client{Timeout: timeout}
	opts := []meilisdk.Option{meilisdk.WithCustomClient(httpClient)}
	if apiKey := strings.TrimSpace(config.GetApiKey()); apiKey != "" {
		httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
			return fmt.Errorf("meilisearch: redirects are disabled when api_key is configured")
		}
		opts = append(opts, meilisdk.WithAPIKey(apiKey))
	}

	client := meilisdk.New(host, opts...)
	return client, func() { client.Close() }, nil
}

// New constructs a required Meilisearch ServiceManager and fails if host is unconfigured.
func New(cfg *meilisearchpb.Meilisearch) (meilisdk.ServiceManager, func(), error) {
	client, cleanup, err := NewOptional(cfg)
	if err != nil {
		return nil, nil, err
	}
	if client == nil {
		return nil, nil, fmt.Errorf("meilisearch: host configuration is required")
	}
	return client, cleanup, nil
}

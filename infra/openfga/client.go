// Package openfga maps Servora configuration to the official OpenFGA SDK
// client. It intentionally does not wrap the SDK data plane.
package openfga

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	openfgaconfpb "github.com/Servora-Kit/servora/api/go/servora/infra/openfga/v1"
	fgaclient "github.com/openfga/go-sdk/client"
	fgacredentials "github.com/openfga/go-sdk/credentials"
	"google.golang.org/protobuf/proto"
)

const discoveryTimeout = 10 * time.Second

// NewOptional constructs an optional OpenFGA SDK client.
// When cfg is nil or api_url is blank, it returns (nil, nil).
func NewOptional(cfg *openfgaconfpb.OpenFGA) (*fgaclient.OpenFgaClient, error) {
	if cfg == nil || strings.TrimSpace(cfg.GetApiUrl()) == "" {
		return nil, nil
	}
	return New(cfg)
}

// New constructs and returns the official OpenFGA SDK client.
//
// When store_id is set, construction performs no network requests and leaves
// an empty model_id unset. When store_id is omitted and store_name is set,
// construction resolves the unique store ID by exact name and, if model_id is
// empty, resolves the store's latest authorization model ID.
func New(cfg *openfgaconfpb.OpenFGA) (*fgaclient.OpenFgaClient, error) {
	if cfg == nil {
		return nil, fmt.Errorf("openfga: config is nil")
	}
	config := proto.Clone(cfg).(*openfgaconfpb.OpenFGA)
	if err := config.Apply(); err != nil {
		return nil, fmt.Errorf("openfga: config: %w", err)
	}

	storeID := strings.TrimSpace(config.GetStoreId())
	storeName := strings.TrimSpace(config.GetStoreName())
	modelID := strings.TrimSpace(config.GetModelId())
	if storeID == "" && storeName == "" {
		return nil, fmt.Errorf("openfga: config: store_id or store_name is required")
	}

	sdkConfig := &fgaclient.ClientConfiguration{
		ApiUrl:               config.GetApiUrl(),
		StoreId:              storeID,
		AuthorizationModelId: modelID,
	}
	if token := config.GetApiToken(); token != "" {
		endpoint, err := url.ParseRequestURI(config.GetApiUrl())
		if err != nil || endpoint.User != nil || endpoint.Hostname() == "" || !strings.EqualFold(endpoint.Scheme, "https") {
			return nil, fmt.Errorf("openfga: api_token requires an https api_url with a valid hostname")
		}
		baseClient := http.DefaultClient
		if baseClient == nil {
			baseClient = new(http.Client)
		}
		httpClient := *baseClient
		httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
			return fmt.Errorf("openfga: redirects are disabled when api_token is configured")
		}
		sdkConfig.HTTPClient = &httpClient
		sdkConfig.Credentials = &fgacredentials.Credentials{
			Method: fgacredentials.CredentialsMethodApiToken,
			Config: &fgacredentials.Config{ApiToken: token},
		}
	}

	client, err := fgaclient.NewSdkClient(sdkConfig)
	if err != nil {
		return nil, fmt.Errorf("openfga: construct SDK client: %w", err)
	}
	if storeID == "" {
		if err := resolveStoreAndModel(client, storeName, modelID); err != nil {
			return nil, err
		}
	}
	return client, nil
}

func resolveStoreAndModel(client *fgaclient.OpenFgaClient, storeName, modelID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), discoveryTimeout)
	defer cancel()

	var matchedIDs []string
	var continuationToken string
	seenTokens := make(map[string]struct{})
	for {
		opts := fgaclient.ClientListStoresOptions{Name: &storeName}
		if continuationToken != "" {
			opts.ContinuationToken = &continuationToken
		}
		resp, err := client.ListStores(ctx).Options(opts).Execute()
		if err != nil {
			return fmt.Errorf("openfga: list stores for %q: %w", storeName, err)
		}
		for _, store := range resp.GetStores() {
			if store.GetName() == storeName && !store.HasDeletedAt() && store.GetId() != "" {
				matchedIDs = append(matchedIDs, store.GetId())
			}
		}
		next := resp.GetContinuationToken()
		if next == "" {
			break
		}
		if _, dup := seenTokens[next]; dup {
			return fmt.Errorf("openfga: list stores for %q repeated continuation token", storeName)
		}
		seenTokens[next] = struct{}{}
		continuationToken = next
	}

	if len(matchedIDs) == 0 {
		return fmt.Errorf("openfga: store %q not found", storeName)
	}
	if len(matchedIDs) > 1 {
		return fmt.Errorf("openfga: multiple stores found with name %q", storeName)
	}
	storeID := matchedIDs[0]
	if err := client.SetStoreId(storeID); err != nil {
		return fmt.Errorf("openfga: set discovered store id: %w", err)
	}

	if modelID != "" {
		return nil
	}
	modelResp, err := client.ReadLatestAuthorizationModel(ctx).Execute()
	if err != nil {
		return fmt.Errorf("openfga: read latest authorization model for store %q (%s): %w", storeName, storeID, err)
	}
	var latestID string
	if model, ok := modelResp.GetAuthorizationModelOk(); ok {
		latestID = model.GetId()
	}
	if latestID == "" {
		return fmt.Errorf("openfga: store %q (%s) has no authorization model", storeName, storeID)
	}
	if err := client.SetAuthorizationModelId(latestID); err != nil {
		return fmt.Errorf("openfga: set discovered authorization model id: %w", err)
	}
	return nil
}

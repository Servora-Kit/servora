package openfga

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	openfgaconfpb "github.com/Servora-Kit/servora/api/go/servora/infra/openfga/v1"
	fgaclient "github.com/openfga/go-sdk/client"
	"google.golang.org/protobuf/proto"
)

const (
	testStoreID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	testModelID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
)

func TestNewOptional(t *testing.T) {
	if client, err := NewOptional(nil); err != nil || client != nil {
		t.Fatalf("NewOptional(nil) = (%v, %v), want (nil, nil)", client, err)
	}
	if client, err := NewOptional(&openfgaconfpb.OpenFGA{}); err != nil || client != nil {
		t.Fatalf("NewOptional(empty) = (%v, %v), want (nil, nil)", client, err)
	}
	if client, err := NewOptional(&openfgaconfpb.OpenFGA{ApiUrl: proto.String("   ")}); err != nil || client != nil {
		t.Fatalf("NewOptional(blank) = (%v, %v), want (nil, nil)", client, err)
	}
	if _, err := NewOptional(&openfgaconfpb.OpenFGA{ApiUrl: proto.String("http://127.0.0.1")}); err == nil {
		t.Fatal("NewOptional(configured without store) succeeded, want error")
	}
}

func TestNewValidation(t *testing.T) {
	tests := []struct {
		name string
		cfg  *openfgaconfpb.OpenFGA
	}{
		{name: "nil"},
		{name: "missing api url", cfg: &openfgaconfpb.OpenFGA{StoreId: proto.String(testStoreID)}},
		{name: "missing store", cfg: &openfgaconfpb.OpenFGA{ApiUrl: proto.String("http://127.0.0.1")}},
		{name: "empty store id without store name", cfg: &openfgaconfpb.OpenFGA{ApiUrl: proto.String("http://127.0.0.1"), StoreId: proto.String("")}},
		{name: "whitespace store name", cfg: &openfgaconfpb.OpenFGA{ApiUrl: proto.String("http://127.0.0.1"), StoreName: "   "}},
		{name: "token over HTTP", cfg: &openfgaconfpb.OpenFGA{ApiUrl: proto.String("http://openfga.example"), StoreId: proto.String(testStoreID), ApiToken: "secret-token"}},
		{name: "token over HTTP with store name", cfg: &openfgaconfpb.OpenFGA{ApiUrl: proto.String("http://openfga.example"), StoreName: "servora", ApiToken: "secret-token"}},
		{name: "token without hostname", cfg: &openfgaconfpb.OpenFGA{ApiUrl: proto.String("https://:443"), StoreId: proto.String(testStoreID), ApiToken: "secret-token"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client, err := New(test.cfg)
			if err == nil || client != nil || strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("client=%v error=%v", client, err)
			}
		})
	}
}

func TestNewMapsConfigWithoutMutationOrConstructorNetwork(t *testing.T) {
	var requests atomic.Int32
	captured := make(chan string, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		body, _ := io.ReadAll(request.Body)
		captured <- request.Header.Get("Authorization") + "\n" + request.URL.Path + "\n" + string(body)
		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(`{"allowed":true}`))
	}))
	defer server.Close()

	previousDefault := http.DefaultClient
	http.DefaultClient = server.Client()
	defer func() { http.DefaultClient = previousDefault }()

	config := &openfgaconfpb.OpenFGA{ApiUrl: proto.String(server.URL), StoreId: proto.String(testStoreID), ModelId: testModelID, ApiToken: "secret-token"}
	if redacted := config.Redact(); strings.Contains(redacted, "secret-token") {
		t.Fatalf("Redact() leaked api_token: %s", redacted)
	}
	before := proto.Clone(config)
	client, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 || !proto.Equal(config, before) {
		t.Fatalf("constructor requests=%d config mutated=%v", requests.Load(), !proto.Equal(config, before))
	}

	response, err := client.Check(context.Background()).Body(fgaclient.ClientCheckRequest{User: "user:alice", Relation: "reader", Object: "document:doc-1"}).Execute()
	if err != nil || !response.GetAllowed() {
		t.Fatalf("allowed=%v error=%v", response.GetAllowed(), err)
	}
	request := strings.Split(<-captured, "\n")
	if request[0] != "Bearer secret-token" || !strings.Contains(request[1], "/stores/"+testStoreID+"/check") || !strings.Contains(request[2], testModelID) {
		t.Fatalf("request=%q", request)
	}
}

func TestNewDisablesRedirectsWhenTokenConfigured(t *testing.T) {
	var plaintextHits atomic.Int32
	plaintext := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { plaintextHits.Add(1) }))
	defer plaintext.Close()
	secure := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		http.Redirect(response, request, plaintext.URL, http.StatusTemporaryRedirect)
	}))
	defer secure.Close()

	previousDefault := http.DefaultClient
	http.DefaultClient = secure.Client()
	defer func() { http.DefaultClient = previousDefault }()

	client, err := New(&openfgaconfpb.OpenFGA{ApiUrl: proto.String(secure.URL), StoreId: proto.String(testStoreID), ApiToken: "secret-token"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Check(context.Background()).Body(fgaclient.ClientCheckRequest{User: "user:alice", Relation: "reader", Object: "document:doc-1"}).Execute()
	if err == nil || plaintextHits.Load() != 0 || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error=%v plaintext hits=%d", err, plaintextHits.Load())
	}
}

func TestNewLeavesEmptyModelUnset(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("constructor performed network request") }))
	defer server.Close()
	client, err := New(&openfgaconfpb.OpenFGA{ApiUrl: proto.String(server.URL), StoreId: proto.String(testStoreID)})
	if err != nil {
		t.Fatal(err)
	}
	modelID, err := client.GetAuthorizationModelId()
	if err != nil || modelID != "" {
		t.Fatalf("modelID=%q error=%v", modelID, err)
	}
}

func TestNewStoreIDTakesPrecedenceOverStoreNameWithoutNetwork(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("constructor performed network request") }))
	defer server.Close()
	client, err := New(&openfgaconfpb.OpenFGA{
		ApiUrl:    proto.String(server.URL),
		StoreId:   proto.String(testStoreID),
		StoreName: "servora",
		ModelId:   testModelID,
	})
	if err != nil {
		t.Fatal(err)
	}
	storeID, err := client.GetStoreId()
	if err != nil || storeID != testStoreID {
		t.Fatalf("storeID=%q error=%v", storeID, err)
	}
	modelID, err := client.GetAuthorizationModelId()
	if err != nil || modelID != testModelID {
		t.Fatalf("modelID=%q error=%v", modelID, err)
	}
}

func TestNewDiscoversStoreAndLatestModelByStoreName(t *testing.T) {
	var listCalls, modelCalls atomic.Int32
	capturedCheck := make(chan string, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			t.Errorf("unexpected authorization header: %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/stores":
			listCalls.Add(1)
			if r.URL.Query().Get("name") != "servora" {
				t.Errorf("unexpected store name query: %q", r.URL.Query().Get("name"))
			}
			if r.URL.Query().Get("continuation_token") == "" {
				_, _ = w.Write([]byte(`{"stores":[{"id":"01OTHER","name":"other"},{"id":"01DELETED","name":"servora","deleted_at":"2026-01-01T00:00:00Z"}],"continuation_token":"page-2"}`))
				return
			}
			_, _ = w.Write([]byte(`{"stores":[{"id":"` + testStoreID + `","name":"servora"}],"continuation_token":""}`))
		case r.Method == http.MethodGet && r.URL.Path == "/stores/"+testStoreID+"/authorization-models":
			modelCalls.Add(1)
			_, _ = w.Write([]byte(`{"authorization_models":[{"id":"` + testModelID + `","schema_version":"1.1","type_definitions":[]}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/stores/"+testStoreID+"/check":
			body, _ := io.ReadAll(r.Body)
			capturedCheck <- string(body)
			_, _ = w.Write([]byte(`{"allowed":true}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	previousDefault := http.DefaultClient
	http.DefaultClient = server.Client()
	defer func() { http.DefaultClient = previousDefault }()

	cfg := &openfgaconfpb.OpenFGA{
		ApiUrl:    proto.String(server.URL),
		StoreId:   proto.String(""),
		StoreName: "servora",
		ApiToken:  "secret-token",
	}
	before := proto.Clone(cfg)

	client, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(cfg, before) {
		t.Fatal("input config was mutated")
	}
	if listCalls.Load() != 2 || modelCalls.Load() != 1 {
		t.Fatalf("listCalls=%d modelCalls=%d", listCalls.Load(), modelCalls.Load())
	}
	storeID, err := client.GetStoreId()
	if err != nil || storeID != testStoreID {
		t.Fatalf("storeID=%q error=%v", storeID, err)
	}
	modelID, err := client.GetAuthorizationModelId()
	if err != nil || modelID != testModelID {
		t.Fatalf("modelID=%q error=%v", modelID, err)
	}

	resp, err := client.Check(context.Background()).Body(fgaclient.ClientCheckRequest{
		User: "user:alice", Relation: "reader", Object: "document:doc-1",
	}).Execute()
	if err != nil || !resp.GetAllowed() {
		t.Fatalf("allowed=%v error=%v", resp.GetAllowed(), err)
	}
	if body := <-capturedCheck; !strings.Contains(body, testModelID) {
		t.Fatalf("check body missing discovered model ID: %s", body)
	}
}

func TestNewDiscoversStoreOnlyWhenModelIDConfigured(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/stores" {
			_, _ = w.Write([]byte(`{"stores":[{"id":"` + testStoreID + `","name":"servora"}],"continuation_token":""}`))
			return
		}
		t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()

	client, err := New(&openfgaconfpb.OpenFGA{
		ApiUrl:    proto.String(server.URL),
		StoreName: "servora",
		ModelId:   testModelID,
	})
	if err != nil {
		t.Fatal(err)
	}
	storeID, err := client.GetStoreId()
	if err != nil || storeID != testStoreID {
		t.Fatalf("storeID=%q error=%v", storeID, err)
	}
	modelID, err := client.GetAuthorizationModelId()
	if err != nil || modelID != testModelID {
		t.Fatalf("modelID=%q error=%v", modelID, err)
	}
}

func TestNewStoreNameDiscoveryErrors(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		wantErr string
	}{
		{
			name: "not found",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"stores":[],"continuation_token":""}`))
			},
			wantErr: "not found",
		},
		{
			name: "multiple matches",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"stores":[{"id":"01A","name":"servora"},{"id":"01B","name":"servora"}],"continuation_token":""}`))
			},
			wantErr: "multiple stores",
		},
		{
			name: "no authorization model",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/stores" {
					_, _ = w.Write([]byte(`{"stores":[{"id":"` + testStoreID + `","name":"servora"}],"continuation_token":""}`))
					return
				}
				_, _ = w.Write([]byte(`{"authorization_models":[]}`))
			},
			wantErr: "no authorization model",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			client, err := New(&openfgaconfpb.OpenFGA{
				ApiUrl:    proto.String(server.URL),
				StoreName: "servora",
			})
			if err == nil || client != nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("client=%v err=%v, want substring %q", client, err, tc.wantErr)
			}
		})
	}
}

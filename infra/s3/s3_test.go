package s3

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	s3pb "github.com/Servora-Kit/servora/api/go/servora/infra/s3/v1"
	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestNewOptionalValidation(t *testing.T) {
	client, cleanup, err := NewOptional(nil)
	if err != nil || client != nil || cleanup == nil {
		t.Fatalf("nil config got (client=%v, hasCleanup=%v, err=%v), want (nil, true, nil)", client, cleanup != nil, err)
	}
	cleanup()

	client, cleanup, err = NewOptional(&s3pb.S3{})
	if err != nil || client != nil || cleanup == nil {
		t.Fatalf("empty endpoint got (client=%v, hasCleanup=%v, err=%v), want (nil, true, nil)", client, cleanup != nil, err)
	}
	cleanup()

	if _, _, err := New(&s3pb.S3{}); err == nil {
		t.Fatal("New with empty endpoint succeeded, want error")
	}

	invalidCases := []*s3pb.S3{
		{Endpoint: "http://user:pass@localhost:9000", Bucket: "blog", AccessKeyId: "ak", SecretAccessKey: "sk"},
		{Endpoint: "http://localhost:9000", PublicEndpoint: "ftp://s3.servora.localhost", Bucket: "blog", AccessKeyId: "ak", SecretAccessKey: "sk"},
		{Endpoint: "http://localhost:9000", AccessKeyId: "ak", SecretAccessKey: "sk"},
		{Endpoint: "http://localhost:9000", Bucket: "blog", AccessKeyId: "ak"},
	}
	for i, tc := range invalidCases {
		if _, _, err := New(tc); err == nil {
			t.Fatalf("case %d: New succeeded for invalid config, want error", i)
		}
	}
}

func TestDualEndpointPresignAndBucketBootstrap(t *testing.T) {
	var (
		mu          sync.Mutex
		bucketReady bool
		policyBody  string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/blog":
			if !bucketReady {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && r.URL.Path == "/blog" && r.URL.RawQuery == "":
			bucketReady = true
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && r.URL.Path == "/blog" && strings.Contains(r.URL.RawQuery, "policy"):
			raw, _ := io.ReadAll(r.Body)
			policyBody = string(raw)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, cleanup, err := New(&s3pb.S3{
		Endpoint:        srv.URL,
		PublicEndpoint:  "https://s3.servora.localhost:8443/",
		Bucket:          "blog",
		AccessKeyId:     "rustfsadmin",
		SecretAccessKey: "rustfsadmin",
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer cleanup()

	if err := client.EnsurePublicReadBucket(t.Context()); err != nil {
		t.Fatalf("EnsurePublicReadBucket failed: %v", err)
	}
	if !bucketReady {
		t.Fatal("expected CreateBucket to be invoked when HeadBucket returned 404")
	}
	if !strings.Contains(policyBody, "arn:aws:s3:::blog/*") {
		t.Fatalf("unexpected bucket policy body: %s", policyBody)
	}

	gotURL := client.ObjectURL("attachments/2026/12/demo file.png")
	wantURL := "https://s3.servora.localhost:8443/blog/attachments/2026/12/demo%20file.png"
	if gotURL != wantURL {
		t.Fatalf("ObjectURL got %q, want %q", gotURL, wantURL)
	}

	presigned, err := client.Presign.PresignPutObject(t.Context(), &awss3.PutObjectInput{
		Bucket:      aws.String(client.Bucket()),
		Key:         aws.String("attachments/2026/12/demo.png"),
		ContentType: aws.String("image/png"),
	})
	if err != nil {
		t.Fatalf("PresignPutObject failed: %v", err)
	}
	parsedPresign, err := url.Parse(presigned.URL)
	if err != nil {
		t.Fatalf("parse presigned URL: %v", err)
	}
	if parsedPresign.Host != "s3.servora.localhost:8443" || parsedPresign.Scheme != "https" {
		t.Fatalf("presigned URL got %q, want https://s3.servora.localhost:8443/...", presigned.URL)
	}
	if gotHost := presigned.SignedHeader.Get("Host"); gotHost != "" && gotHost != "s3.servora.localhost:8443" {
		t.Fatalf("SignedHeader Host got %q, want s3.servora.localhost:8443", gotHost)
	}
}

package nats

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	natspb "github.com/Servora-Kit/servora/api/go/servora/infra/nats/v1"
	tlsv1 "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/types/known/durationpb"
)

func startTestServer(t *testing.T, configure func(*natsserver.Options)) string {
	t.Helper()
	opts := &natsserver.Options{
		Host:      "127.0.0.1",
		Port:      -1,
		JetStream: true,
		StoreDir:  t.TempDir(),
		NoLog:     true,
		NoSigs:    true,
	}
	if configure != nil {
		configure(opts)
	}
	ns, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatalf("natsserver.NewServer: %v", err)
	}
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		ns.Shutdown()
		t.Fatal("embedded nats-server not ready in time")
	}
	t.Cleanup(ns.Shutdown)
	return ns.ClientURL()
}

func TestBuildOptionsValidationAndImmutability(t *testing.T) {
	if _, err := BuildOptions(nil); err == nil {
		t.Fatal("BuildOptions(nil) succeeded, want error")
	}
	if _, err := BuildOptions(&natspb.NATS{}); err == nil {
		t.Fatal("BuildOptions(empty urls) succeeded, want error")
	}

	input := &natspb.NATS{
		Urls: []string{"nats://127.0.0.1:4222"},
		Name: "test-client",
		Auth: &natspb.NATS_Auth{Token: "   "},
	}
	opts, err := BuildOptions(input)
	if err != nil {
		t.Fatalf("BuildOptions(valid blank token): %v", err)
	}
	if len(opts) == 0 {
		t.Fatal("BuildOptions returned empty options")
	}
	if input.GetTimeout() != nil {
		t.Fatalf("BuildOptions mutated input timeout: %v", input.GetTimeout())
	}

	cases := []struct {
		name string
		cfg  *natspb.NATS
	}{
		{
			name: "partial username only",
			cfg: &natspb.NATS{
				Urls: []string{"nats://127.0.0.1:4222"},
				Auth: &natspb.NATS_Auth{Username: "alice"},
			},
		},
		{
			name: "partial password only",
			cfg: &natspb.NATS{
				Urls: []string{"nats://127.0.0.1:4222"},
				Auth: &natspb.NATS_Auth{Password: "secret"},
			},
		},
		{
			name: "mutually exclusive token and userpass",
			cfg: &natspb.NATS{
				Urls: []string{"nats://127.0.0.1:4222"},
				Auth: &natspb.NATS_Auth{Token: "tok", Username: "alice", Password: "secret"},
			},
		},
		{
			name: "invalid tls config",
			cfg: &natspb.NATS{
				Urls: []string{"nats://127.0.0.1:4222"},
				Tls:  &tlsv1.TLS{Enable: true, CaPath: "/nonexistent/ca.pem"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildOptions(tc.cfg); err == nil {
				t.Fatalf("BuildOptions(%s) succeeded, want error", tc.name)
			}
		})
	}
}

func TestConfigRedaction(t *testing.T) {
	cfg := &natspb.NATS{
		Urls: []string{"nats://nats:4222"},
		Auth: &natspb.NATS_Auth{
			Token:    "super-secret-token",
			Username: "svc",
			Password: "super-secret-password",
		},
	}
	redacted := cfg.Redact()
	if strings.Contains(redacted, "super-secret-token") {
		t.Fatalf("Redact() leaked token: %s", redacted)
	}
	if strings.Contains(redacted, "super-secret-password") {
		t.Fatalf("Redact() leaked password: %s", redacted)
	}
	if cfg.GetAuth().GetToken() != "super-secret-token" || cfg.GetAuth().GetPassword() != "super-secret-password" {
		t.Fatal("Redact mutated original config")
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestNewAndNewOptionalLifecycle(t *testing.T) {
	// Unconfigured NewOptional returns (nil, non-nil noop cleanup, nil).
	js, cleanup, err := NewOptional(nil, nil)
	if err != nil || js != nil || cleanup == nil {
		t.Fatalf("NewOptional(nil) = (%v, %t, %v), want (nil, true, nil)", js, cleanup != nil, err)
	}
	cleanup()

	js, cleanup, err = NewOptional(&natspb.NATS{}, nil)
	if err != nil || js != nil || cleanup == nil {
		t.Fatalf("NewOptional(empty) = (%v, %t, %v), want (nil, true, nil)", js, cleanup != nil, err)
	}
	cleanup()

	js, cleanup, err = NewOptional(&natspb.NATS{Urls: []string{""}}, nil)
	if err != nil || js != nil || cleanup == nil {
		t.Fatalf("NewOptional(blank placeholder) = (%v, %t, %v), want (nil, true, nil)", js, cleanup != nil, err)
	}
	cleanup()

	// Required New fails when unconfigured or blank.
	if _, _, err := New(nil, nil); err == nil {
		t.Fatal("New(nil) succeeded, want error")
	}
	if _, _, err := New(&natspb.NATS{}, nil); err == nil {
		t.Fatal("New(empty) succeeded, want error")
	}
	if _, _, err := New(&natspb.NATS{Urls: []string{""}}, nil); err == nil {
		t.Fatal("New(blank placeholder) succeeded, want error")
	}

	// Token-authenticated embedded JetStream server.
	url := startTestServer(t, func(o *natsserver.Options) {
		o.Authorization = "test-token"
	})

	// Wrong token fails.
	if _, _, err := New(&natspb.NATS{
		Urls:    []string{url},
		Timeout: durationpb.New(time.Second),
		Auth:    &natspb.NATS_Auth{Token: "wrong-token"},
	}, nil); err == nil {
		t.Fatal("New(wrong token) succeeded, want auth error")
	}

	var logBuf syncBuffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))

	js, cleanup, err = NewOptional(&natspb.NATS{
		Urls:    []string{url},
		Name:    "infra-nats-test",
		Timeout: durationpb.New(2 * time.Second),
		Auth:    &natspb.NATS_Auth{Token: "test-token"},
	}, logger)
	if err != nil || js == nil || cleanup == nil {
		t.Fatalf("NewOptional(valid) = (%v, %t, %v)", js, cleanup != nil, err)
	}
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name:     "TEST_EVENTS",
		Subjects: []string{"test.events"},
	}); err != nil {
		t.Fatalf("CreateStream: %v", err)
	}

	ackF, err := js.PublishMsgAsync(&nats.Msg{
		Subject: "test.events",
		Data:    []byte("hello"),
	}, jetstream.WithMsgID("msg-1"))
	if err != nil {
		t.Fatalf("PublishMsgAsync: %v", err)
	}
	select {
	case ack := <-ackF.Ok():
		if ack.Stream != "TEST_EVENTS" || ack.Sequence != 1 {
			t.Fatalf("unexpected ack: %+v", ack)
		}
	case err := <-ackF.Err():
		t.Fatalf("async ack error: %v", err)
	case <-ctx.Done():
		t.Fatal("timed out waiting for async publish ack")
	}

	// Publish to unbound subject triggers async error handler log without crashing.
	if _, err := js.PublishMsgAsync(&nats.Msg{
		Subject: "unbound.subject",
		Data:    []byte("orphan"),
	}, jetstream.WithMsgID("orphan-1")); err != nil {
		t.Fatalf("PublishMsgAsync(unbound): %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(logBuf.String(), "async jetstream publish failed") &&
			strings.Contains(logBuf.String(), "orphan-1") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(logBuf.String(), "orphan-1") {
		t.Fatalf("expected async publish error log with msg_id=orphan-1, got: %s", logBuf.String())
	}
}

func TestNewWithUserPasswordAuth(t *testing.T) {
	url := startTestServer(t, func(o *natsserver.Options) {
		o.Username = "plateau"
		o.Password = "s3cr3t"
	})

	js, cleanup, err := New(&natspb.NATS{
		Urls: []string{url},
		Auth: &natspb.NATS_Auth{Username: "plateau", Password: "s3cr3t"},
	}, nil)
	if err != nil {
		t.Fatalf("New(user/pass): %v", err)
	}
	defer cleanup()
	if !js.Conn().IsConnected() {
		t.Fatal("expected connected NATS client")
	}
}

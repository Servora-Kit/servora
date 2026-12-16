package nats

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natspb "github.com/Servora-Kit/servora/api/go/servora/infra/nats/v1"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/types/known/durationpb"
)

func startEmbeddedJetStream(t *testing.T, enableJS bool) string {
	t.Helper()
	opts := &natsserver.Options{
		Host:      "127.0.0.1",
		Port:      -1,
		JetStream: enableJS,
		StoreDir:  t.TempDir(),
		NoLog:     true,
		NoSigs:    true,
	}
	ns, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatalf("natsserver.NewServer: %v", err)
	}
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		ns.Shutdown()
		t.Fatal("embedded nats-server not ready")
	}
	t.Cleanup(ns.Shutdown)
	return ns.ClientURL()
}

func TestNewServerValidationAndFailFast(t *testing.T) {
	noop := func(context.Context, []jetstream.Msg) error { return nil }

	if _, err := NewServer(nil, WithSubscription(Subscription{Stream: "S", Consumer: "C", Handler: noop})); err == nil {
		t.Fatal("NewServer(nil cfg) succeeded, want error")
	}
	if _, err := NewServer(&natspb.NATS{Urls: []string{"nats://127.0.0.1:1"}}); err == nil {
		t.Fatal("NewServer(no subscriptions) succeeded, want error")
	}
	if _, err := NewServer(&natspb.NATS{Urls: []string{"nats://127.0.0.1:1"}},
		WithSubscription(Subscription{Stream: "S", Consumer: "C", Handler: noop}),
		WithSubscription(Subscription{Stream: "S", Consumer: "C", Handler: noop}),
	); err == nil {
		t.Fatal("NewServer(duplicate subscription) succeeded, want error")
	}

	// JetStream disabled must fail fast.
	noJSURL := startEmbeddedJetStream(t, false)
	if _, err := NewServer(
		&natspb.NATS{Urls: []string{noJSURL}, Timeout: durationpb.New(time.Second)},
		WithSubscription(Subscription{Stream: "MISSING", Consumer: "c1", Handler: noop}),
	); err == nil {
		t.Fatal("NewServer(jetstream disabled) succeeded, want error")
	}

	// Missing stream with StreamConfig == nil must fail fast.
	jsURL := startEmbeddedJetStream(t, true)
	if _, err := NewServer(
		&natspb.NATS{Urls: []string{jsURL}, Timeout: durationpb.New(time.Second)},
		WithSubscription(Subscription{Stream: "MISSING", Consumer: "c1", Handler: noop}),
	); err == nil {
		t.Fatal("NewServer(missing stream without StreamConfig) succeeded, want error")
	}
}

func TestServerAutoCreatePreservesExistingStreamBatchRetryAndTailFlush(t *testing.T) {
	jsURL := startEmbeddedJetStream(t, true)
	nc, err := nats.Connect(jsURL)
	if err != nil {
		t.Fatalf("nats.Connect: %v", err)
	}
	defer nc.Close()

	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Pre-create one stream with custom MaxMsgs=777 to verify Server does NOT overwrite operator config.
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name:     "EXISTING_STREAM",
		Subjects: []string{"existing.events"},
		MaxMsgs:  777,
	}); err != nil {
		t.Fatalf("CreateStream(existing): %v", err)
	}

	var (
		mu             sync.Mutex
		receivedAuto   []string
		receivedExist  []string
		failFirstBatch atomic.Bool
	)
	failFirstBatch.Store(true)

	srv, err := NewServer(
		&natspb.NATS{Urls: []string{jsURL}, Timeout: durationpb.New(2 * time.Second)},
		WithBatchSize(2),
		WithFlushInterval(50*time.Millisecond),
		WithRetryBackoff(40*time.Millisecond),
		WithStopTimeout(2*time.Second),
		WithSubscription(Subscription{
			Stream:        "AUTO_STREAM",
			Consumer:      "auto-consumer",
			FilterSubject: "auto.events",
			StreamConfig: &jetstream.StreamConfig{
				Subjects: []string{"auto.events"},
				Storage:  jetstream.FileStorage,
			},
			Handler: func(_ context.Context, msgs []jetstream.Msg) error {
				if failFirstBatch.Swap(false) {
					return errors.New("simulated downstream outage")
				}
				mu.Lock()
				defer mu.Unlock()
				for _, m := range msgs {
					receivedAuto = append(receivedAuto, string(m.Data()))
				}
				return nil
			},
		}),
		WithSubscription(Subscription{
			Stream:        "EXISTING_STREAM",
			Consumer:      "exist-consumer",
			FilterSubject: "existing.events",
			StreamConfig: &jetstream.StreamConfig{
				Subjects: []string{"existing.events"},
				MaxMsgs:  10, // must NOT overwrite existing MaxMsgs=777
			},
			Handler: func(_ context.Context, msgs []jetstream.Msg) error {
				mu.Lock()
				defer mu.Unlock()
				for _, m := range msgs {
					receivedExist = append(receivedExist, string(m.Data()))
				}
				return nil
			},
		}),
	)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// Verify operator-configured stream was not overwritten.
	existStream, err := js.Stream(ctx, "EXISTING_STREAM")
	if err != nil {
		t.Fatalf("js.Stream(EXISTING_STREAM): %v", err)
	}
	if existStream.CachedInfo().Config.MaxMsgs != 777 {
		t.Fatalf("existing stream MaxMsgs = %d, want 777 (must not overwrite)", existStream.CachedInfo().Config.MaxMsgs)
	}

	startErrCh := make(chan error, 1)
	go func() {
		startErrCh <- srv.Start(context.Background())
	}()

	for _, body := range []string{"a1", "a2", "a3"} {
		if _, err := js.Publish(ctx, "auto.events", []byte(body)); err != nil {
			t.Fatalf("Publish(auto %s): %v", body, err)
		}
	}
	if _, err := js.Publish(ctx, "existing.events", []byte("e1")); err != nil {
		t.Fatalf("Publish(existing): %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := len(receivedAuto) == 3 && len(receivedExist) == 1
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mu.Lock()
	gotAuto := append([]string(nil), receivedAuto...)
	gotExist := append([]string(nil), receivedExist...)
	mu.Unlock()

	if len(gotAuto) != 3 {
		t.Fatalf("receivedAuto = %v, want 3 messages after NakWithDelay retry", gotAuto)
	}
	if len(gotExist) != 1 || gotExist[0] != "e1" {
		t.Fatalf("receivedExist = %v, want [e1]", gotExist)
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer stopCancel()
	if err := srv.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-startErrCh; err != nil {
		t.Fatalf("Start returned error: %v", err)
	}
}

package http

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	serverv1 "github.com/Servora-Kit/servora/api/go/servora/transport/server/v1"
	"github.com/go-kratos/kratos/v3/middleware"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type streamTestActorKey struct{}

func TestStreamContext_SSEDisconnectAndTimeoutImmunity(t *testing.T) {
	silentEntered := make(chan struct{})
	silentCanceled := make(chan error, 1)
	activeCanceled := make(chan error, 1)

	injectActorMW := func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			return next(context.WithValue(ctx, streamTestActorKey{}, "tenant-alice"), req)
		}
	}

	srv := mustServer(t,
		WithConfig(&serverv1.Server_HTTP{
			Listen: &serverv1.Server_Listen{
				Addr:    proto.String("127.0.0.1:0"),
				Timeout: durationpb.New(50 * time.Millisecond),
			},
		}),
		WithMiddleware(injectActorMW),
		WithServices(func(s *khttp.Server) {
			// 1. Silent SSE handler: never calls stream.Send, simulating a quiet container log stream.
			s.Route("/").GET("/sse/silent", func(kctx khttp.Context) error {
				stream := khttp.NewServerSentEventServerStream(kctx)
				khttp.SetOperation(kctx, "/test.v1.StreamService/Silent")
				h := kctx.Middleware(func(ctx context.Context, _ any) (any, error) {
					stream.SetContext(ctx)
					sctx, cancel := StreamContext(stream.Context())
					defer cancel()

					if got, _ := sctx.Value(streamTestActorKey{}).(string); got != "tenant-alice" {
						silentCanceled <- errors.New("missing middleware context value")
						return nil, nil
					}
					if _, hasDeadline := sctx.Deadline(); hasDeadline {
						silentCanceled <- errors.New("stream context must not inherit unary server timeout")
						return nil, nil
					}
					close(silentEntered)
					<-sctx.Done()
					silentCanceled <- sctx.Err()
					return nil, nil
				})
				_, err := h(kctx, nil)
				return stream.Close(err)
			})

			// 2. Active SSE handler: flushes initial frame, then blocks silently until client closes connection.
			s.Route("/").GET("/sse/active", func(kctx khttp.Context) error {
				stream := khttp.NewServerSentEventServerStream(kctx)
				khttp.SetOperation(kctx, "/test.v1.StreamService/Active")
				h := kctx.Middleware(func(ctx context.Context, _ any) (any, error) {
					stream.SetContext(ctx)
					sctx, cancel := StreamContext(stream.Context())
					defer cancel()

					if err := stream.Send(wrapperspb.String("hello")); err != nil {
						activeCanceled <- err
						return nil, err
					}
					<-sctx.Done()
					activeCanceled <- sctx.Err()
					return nil, nil
				})
				_, err := h(kctx, nil)
				return stream.Close(err)
			})
		}),
	)

	ep, err := srv.Endpoint()
	if err != nil {
		t.Fatalf("Endpoint() error = %v", err)
	}
	srvCtx, stopSrv := context.WithCancel(context.Background())
	go func() { _ = srv.Start(srvCtx) }()
	t.Cleanup(func() {
		stopSrv()
		_ = srv.Stop(context.Background())
	})

	// Case 1: Silent stream survives past 50ms unary server timeout, then cancels immediately on client disconnect.
	reqCtx, cancelReq := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, ep.String()+"/sse/silent", nil)
	if err != nil {
		t.Fatalf("NewRequest error = %v", err)
	}
	go func() {
		resp, doErr := http.DefaultClient.Do(req)
		if doErr == nil {
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-silentEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for silent SSE handler to start")
	}

	// Wait longer than the 50ms server unary timeout to prove unary timeout does not kill the stream.
	select {
	case unexpectedErr := <-silentCanceled:
		t.Fatalf("silent stream canceled prematurely before client disconnect: %v", unexpectedErr)
	case <-time.After(120 * time.Millisecond):
	}

	cancelReq()
	select {
	case gotErr := <-silentCanceled:
		if !errors.Is(gotErr, context.Canceled) {
			t.Fatalf("silent stream err = %v, want context.Canceled", gotErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("silent stream did not receive client disconnect cancellation")
	}

	// Case 2: Active SSE stream flushes first frame and cancels immediately when client closes response body.
	activeReqCtx, cancelActiveReq := context.WithCancel(context.Background())
	defer cancelActiveReq()
	activeReq, err := http.NewRequestWithContext(activeReqCtx, http.MethodGet, ep.String()+"/sse/active", nil)
	if err != nil {
		t.Fatalf("NewRequest error = %v", err)
	}
	activeReq.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(activeReq)
	if err != nil {
		t.Fatalf("Do(/sse/active) error = %v", err)
	}
	scanner := bufio.NewScanner(resp.Body)
	foundData := false
	for scanner.Scan() {
		if strings.HasPrefix(scanner.Text(), "data:") {
			foundData = true
			break
		}
	}
	if !foundData {
		_ = resp.Body.Close()
		t.Fatal("did not receive initial SSE data frame")
	}

	_ = resp.Body.Close()
	cancelActiveReq()

	select {
	case gotErr := <-activeCanceled:
		if !errors.Is(gotErr, context.Canceled) {
			t.Fatalf("active stream err = %v, want context.Canceled", gotErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("active stream did not receive client disconnect cancellation")
	}
}

func TestStreamContext_PreservesExistingCancellableContext(t *testing.T) {
	parent, parentCancel := context.WithCancel(context.WithValue(context.Background(), streamTestActorKey{}, "grpc-peer"))
	sctx, cancel := StreamContext(parent)
	defer cancel()

	if got, _ := sctx.Value(streamTestActorKey{}).(string); got != "grpc-peer" {
		t.Fatalf("value = %q, want grpc-peer", got)
	}
	parentCancel()
	select {
	case <-sctx.Done():
	default:
		t.Fatal("expected sctx to cancel when parent cancels")
	}
}

func TestStreamContext_ServerShutdownAndSSEKeepAlive(t *testing.T) {
	if err := NewSSEKeepAlive(context.Background(), nil, 0).Ping(); err != nil {
		t.Fatalf("non-HTTP SSEKeepAlive.Ping() error = %v, want nil", err)
	}

	// HTTP server with a silent SSE stream (using NewSSEKeepAlive) and an in-flight unary request.
	// Calling srv.Stop(context.Background()) with NO deadline (matching Kratos default stopTimeout == 0)
	// must cancel the SSE stream immediately via RegisterOnShutdown without aborting the unary request.
	streamCanceled := make(chan error, 1)
	unaryEntered := make(chan struct{})
	releaseUnary := make(chan struct{})
	unaryCtxErr := make(chan error, 1)

	srv := mustServer(t,
		WithConfig(&serverv1.Server_HTTP{
			Listen: &serverv1.Server_Listen{
				Addr:    proto.String("127.0.0.1:0"),
				Timeout: durationpb.New(2 * time.Second),
			},
		}),
		WithServices(func(s *khttp.Server) {
			s.Route("/").GET("/sse/keepalive", func(kctx khttp.Context) error {
				stream := khttp.NewServerSentEventServerStream(kctx)
				khttp.SetOperation(kctx, "/test.v1.StreamService/KeepAlive")
				h := kctx.Middleware(func(ctx context.Context, _ any) (any, error) {
					stream.SetContext(ctx)
					sctx, cancel := StreamContext(stream.Context())
					defer cancel()
					keepAlive := NewSSEKeepAlive(sctx, stream, 20*time.Millisecond)
					if err := keepAlive.Ping(); err != nil {
						return nil, err
					}
					if err := keepAlive.Ping(); err != nil {
						return nil, err
					}
					<-sctx.Done()
					streamCanceled <- sctx.Err()
					return nil, nil
				})
				_, err := h(kctx, nil)
				return stream.Close(err)
			})
			s.Route("/").GET("/unary/inflight", func(kctx khttp.Context) error {
				khttp.SetOperation(kctx, "/test.v1.StreamService/Inflight")
				h := kctx.Middleware(func(ctx context.Context, _ any) (any, error) {
					close(unaryEntered)
					<-releaseUnary
					unaryCtxErr <- ctx.Err()
					return wrapperspb.String("drained"), nil
				})
				out, err := h(kctx, nil)
				if err != nil {
					return err
				}
				return kctx.Result(http.StatusOK, out)
			})
		}),
	)

	ep, err := srv.Endpoint()
	if err != nil {
		t.Fatalf("Endpoint() error = %v", err)
	}
	go func() { _ = srv.Start(context.Background()) }()
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })

	// Connect SSE client: even with zero stream.Send messages, Ping() flushes 200 headers + ": keep-alive".
	sseResp, err := http.Get(ep.String() + "/sse/keepalive")
	if err != nil {
		t.Fatalf("GET /sse/keepalive error = %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", sseResp.StatusCode)
	}
	scanner := bufio.NewScanner(sseResp.Body)
	if !scanner.Scan() || scanner.Text() != ": keep-alive" {
		t.Fatalf("first SSE line = %q, want %q", scanner.Text(), ": keep-alive")
	}

	// Start an in-flight unary HTTP request before triggering server shutdown.
	unaryDone := make(chan error, 1)
	go func() {
		resp, getErr := http.Get(ep.String() + "/unary/inflight")
		if getErr != nil {
			unaryDone <- getErr
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			unaryDone <- errors.New("unexpected unary status")
			return
		}
		unaryDone <- nil
	}()
	<-unaryEntered

	// Trigger srv.Stop with uncanceled context.Background() (zero stopTimeout):
	// RegisterOnShutdown immediately cancels the SSE stream while waiting for the unary request to drain.
	stopDone := make(chan error, 1)
	go func() {
		stopDone <- srv.Stop(context.Background())
	}()

	select {
	case gotErr := <-streamCanceled:
		if !errors.Is(gotErr, context.Canceled) {
			t.Fatalf("HTTP SSE stream err = %v, want context.Canceled", gotErr)
		}
	case <-time.After(time.Second):
		t.Fatal("HTTP SSE stream did not cancel on srv.Stop")
	}

	time.Sleep(30 * time.Millisecond)
	close(releaseUnary)

	if gotCtxErr := <-unaryCtxErr; gotCtxErr != nil {
		t.Fatalf("in-flight unary request ctx.Err() = %v, want nil during drain", gotCtxErr)
	}
	if getErr := <-unaryDone; getErr != nil {
		t.Fatalf("in-flight unary response error = %v, want nil", getErr)
	}
	select {
	case stopErr := <-stopDone:
		if stopErr != nil {
			t.Fatalf("srv.Stop error = %v, want nil", stopErr)
		}
	case <-time.After(time.Second):
		t.Fatal("srv.Stop hung even after stream exit and unary drain")
	}
}

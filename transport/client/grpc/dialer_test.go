package grpc_test

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
	clientv1 "github.com/Servora-Kit/servora/api/go/servora/transport/client/v1"
	clgrpc "github.com/Servora-Kit/servora/transport/client/grpc"
	"github.com/go-kratos/kratos/v3/middleware"
	gogrpc "google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func TestNewDialer_InvalidConfigReturnsError(t *testing.T) {
	_, _, err := clgrpc.NewDialer(clgrpc.WithConfig(&clientv1.Client{
		Services: []*clientv1.Client_Service{
			{
				Name: "iam.service",
				Endpoints: []*clientv1.Client_Endpoint{
					{Protocol: "grpc", Endpoint: "127.0.0.1:10001"},
					{Protocol: "grpc", Endpoint: "127.0.0.1:10002"},
				},
			},
		},
	}))
	if err == nil {
		t.Fatal("expected duplicate client endpoint config error")
	}
}

func TestDialer_ReusesSharedConnectionAndExecutesEndToEndRPC(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := gogrpc.NewServer()
	hs := health.NewServer()
	hs.SetServingStatus("iam", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(srv, hs)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	var mwHits atomic.Int32
	dialer, cleanup, err := clgrpc.NewDialer(
		clgrpc.WithConfig(&clientv1.Client{
			Services: []*clientv1.Client_Service{
				{
					Name: "iam.service",
					Endpoints: []*clientv1.Client_Endpoint{
						{Protocol: "grpc", Endpoint: lis.Addr().String()},
					},
				},
			},
		}),
		clgrpc.WithoutCircuitBreaker(),
		clgrpc.WithMiddleware(func(next middleware.Handler) middleware.Handler {
			return func(ctx context.Context, req any) (any, error) {
				mwHits.Add(1)
				return next(ctx, req)
			}
		}),
	)
	if err != nil {
		t.Fatalf("NewDialer: %v", err)
	}
	defer cleanup()

	const workers = 8
	conns := make([]*gogrpc.ClientConn, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			c, dialErr := dialer.Dial(t.Context(), " iam.service ")
			if dialErr != nil {
				t.Errorf("concurrent Dial: %v", dialErr)
				return
			}
			conns[i] = c
		})
	}
	wg.Wait()

	first := conns[0]
	if first == nil {
		t.Fatal("expected non-nil connection")
	}
	for i := 1; i < workers; i++ {
		if conns[i] != first {
			t.Fatalf("conn[%d] != conn[0]: expected shared *grpc.ClientConn", i)
		}
	}

	other, err := dialer.Dial(t.Context(), lis.Addr().String())
	if err != nil {
		t.Fatalf("Dial direct host:port: %v", err)
	}
	if other == first {
		t.Fatal("expected distinct connection for distinct target")
	}

	resp, err := healthpb.NewHealthClient(first).Check(t.Context(), &healthpb.HealthCheckRequest{Service: "iam"})
	if err != nil || resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("Health.Check = %v, %v", resp, err)
	}
	if mwHits.Load() != 1 {
		t.Fatalf("middleware hits = %d, want 1", mwHits.Load())
	}

	// 外部误关闭单个连接时自动重建自愈。
	_ = first.Close()
	recovered, err := dialer.Dial(t.Context(), "iam.service")
	if err != nil {
		t.Fatalf("Dial after external conn.Close: %v", err)
	}
	if recovered == first || recovered.GetState() == connectivity.Shutdown {
		t.Fatal("expected shutdown connection to be replaced")
	}

	// Close 幂等且关闭后拒绝新拨号。
	if err := dialer.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := dialer.Close(); err != nil {
		t.Fatalf("second Close should be idempotent: %v", err)
	}
	if recovered.GetState() != connectivity.Shutdown {
		t.Fatalf("expected managed connection to be Shutdown after Dialer.Close, got %v", recovered.GetState())
	}
	if _, err := dialer.Dial(t.Context(), "iam.service"); !errors.Is(err, clgrpc.ErrClosed) {
		t.Fatalf("Dial after Close error = %v, want ErrClosed", err)
	}
}

func TestDialer_ValidationAndFailedDialNotCached(t *testing.T) {
	dialer, cleanup, err := clgrpc.NewDialer(clgrpc.WithConfig(&clientv1.Client{
		Services: []*clientv1.Client_Service{
			{
				Name: "broken-tls.service",
				Endpoints: []*clientv1.Client_Endpoint{
					{
						Protocol: "grpc",
						Endpoint: "127.0.0.1:19999",
						Tls:      &tlspb.TLS{Enable: true, CertPath: "/nonexistent-cert.pem"},
					},
				},
			},
		},
	}))
	if err != nil {
		t.Fatalf("NewDialer: %v", err)
	}
	defer cleanup()

	if _, err := dialer.Dial(t.Context(), "   "); err == nil {
		t.Fatal("expected empty target error")
	}

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := dialer.Dial(canceledCtx, "127.0.0.1:19999"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Dial with canceled ctx = %v, want context.Canceled", err)
	}

	for range 2 {
		if _, err := dialer.Dial(t.Context(), "broken-tls.service"); err == nil {
			t.Fatal("expected TLS build error on every attempt without caching nil")
		}
	}
}

func TestDialClient(t *testing.T) {
	if _, err := clgrpc.DialClient(nil, "iam.service", healthpb.NewHealthClient); err == nil {
		t.Fatal("DialClient(nil dialer) succeeded, want error")
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := gogrpc.NewServer()
	hs := health.NewServer()
	hs.SetServingStatus("iam", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(srv, hs)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	dialer, cleanup, err := clgrpc.NewDialer(clgrpc.WithConfig(&clientv1.Client{
		Services: []*clientv1.Client_Service{
			{
				Name: "iam.service",
				Endpoints: []*clientv1.Client_Endpoint{
					{Protocol: "grpc", Endpoint: lis.Addr().String()},
				},
			},
		},
	}))
	if err != nil {
		t.Fatalf("NewDialer: %v", err)
	}
	defer cleanup()

	if _, err := clgrpc.DialClient[healthpb.HealthClient](dialer, "iam.service", nil); err == nil {
		t.Fatal("DialClient(nil constructor) succeeded, want error")
	}

	client, err := clgrpc.DialClient(dialer, "iam.service", healthpb.NewHealthClient)
	if err != nil {
		t.Fatalf("DialClient: %v", err)
	}
	resp, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{Service: "iam"})
	if err != nil || resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("Health.Check via DialClient = %v, %v", resp, err)
	}
}

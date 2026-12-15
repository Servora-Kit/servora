package grpc

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	tlspb "github.com/Servora-Kit/servora/api/go/servora/security/tls/v1"
	serverv1 "github.com/Servora-Kit/servora/api/go/servora/transport/server/v1"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/middleware/recovery"
	"github.com/go-kratos/kratos/v3/transport"
	kgrpc "github.com/go-kratos/kratos/v3/transport/grpc"
	gogrpc "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestNewServer_OptionsAndServices(t *testing.T) {
	if _, err := NewServer(); err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	if _, err := NewServer(WithConfig(nil), WithoutRateLimit(), WithMiddleware(recovery.Recovery())); err != nil {
		t.Fatalf("NewServer(options) error = %v", err)
	}

	callCount := 0
	srv, err := NewServer(WithServices(
		func(*kgrpc.Server) { callCount++ },
		func(*kgrpc.Server) { callCount++ },
	))
	if err != nil || srv == nil {
		t.Fatalf("NewServer(WithServices) = %v, %v", srv, err)
	}
	if callCount != 2 {
		t.Fatalf("registrars called = %d, want 2", callCount)
	}
}

func TestNewServer_TLSAndAdvertiseEndpoints(t *testing.T) {
	certPath, keyPath := writeSelfSignedPair(t, t.TempDir())

	srv, err := NewServer(WithConfig(&serverv1.Server_GRPC{
		Listen: &serverv1.Server_Listen{Addr: proto.String(":0")},
		Tls:    &tlspb.TLS{Enable: true, CertPath: certPath, KeyPath: keyPath},
	}))
	if err != nil {
		t.Fatalf("NewServer(TLS) error = %v", err)
	}
	ep, err := srv.Endpoint()
	if err != nil || ep.Scheme != "grpcs" {
		t.Fatalf("TLS Endpoint = %v, %v", ep, err)
	}

	srv, err = NewServer(WithConfig(&serverv1.Server_GRPC{
		Listen:    &serverv1.Server_Listen{Addr: proto.String("0.0.0.0:0")},
		Advertise: &serverv1.Server_Advertise{Host: "host.docker.internal"},
	}))
	if err != nil {
		t.Fatalf("NewServer(AdvertiseHost) error = %v", err)
	}
	ep, err = srv.Endpoint()
	if err != nil || ep.Host != "host.docker.internal:0" || ep.Scheme != "grpc" || ep.Query().Get("isSecure") != "false" {
		t.Fatalf("AdvertiseHost Endpoint = %v, %v", ep, err)
	}

	srv, err = NewServer(WithConfig(&serverv1.Server_GRPC{
		Listen:    &serverv1.Server_Listen{Addr: proto.String(":0")},
		Advertise: &serverv1.Server_Advertise{Endpoint: "grpc://example.internal:18011?isSecure=false"},
	}))
	if err != nil {
		t.Fatalf("NewServer(AdvertiseEndpoint) error = %v", err)
	}
	ep, err = srv.Endpoint()
	if err != nil || ep.String() != "grpc://example.internal:18011?isSecure=false" {
		t.Fatalf("AdvertiseEndpoint = %v, %v", ep, err)
	}
}

func TestNewServer_ConfigurationErrorsReturnErrorWithoutPanic(t *testing.T) {
	if _, err := NewServer(WithConfig(&serverv1.Server_GRPC{
		Tls: &tlspb.TLS{Enable: true, CertPath: "/missing.pem", KeyPath: "/missing.key"},
	})); err == nil {
		t.Fatal("expected invalid TLS config error")
	}

	if _, err := NewServer(WithConfig(&serverv1.Server_GRPC{
		Listen:    &serverv1.Server_Listen{Addr: proto.String("bad-addr")},
		Advertise: &serverv1.Server_Advertise{Host: "10.0.0.1"},
	})); err == nil {
		t.Fatal("expected invalid bind addr error")
	}
}

type testEchoStreamServer interface {
	Watch(*serverv1.Server_Listen, gogrpc.ServerStreamingServer[serverv1.Server_Listen]) error
}

type echoStreamImpl struct{}

func (echoStreamImpl) Watch(req *serverv1.Server_Listen, stream gogrpc.ServerStreamingServer[serverv1.Server_Listen]) error {
	for range 2 {
		if err := stream.Send(req); err != nil {
			return err
		}
	}
	return nil
}

var testEchoStreamDesc = gogrpc.ServiceDesc{
	ServiceName: "servora.test.v1.EchoStreamService",
	HandlerType: (*testEchoStreamServer)(nil),
	Streams: []gogrpc.StreamDesc{{
		StreamName:    "Watch",
		ServerStreams: true,
		Handler: func(srv any, stream gogrpc.ServerStream) error {
			in := new(serverv1.Server_Listen)
			if err := stream.RecvMsg(in); err != nil {
				return err
			}
			return srv.(testEchoStreamServer).Watch(in, &gogrpc.GenericServerStream[serverv1.Server_Listen, serverv1.Server_Listen]{ServerStream: stream})
		},
	}},
}

func TestNewServer_ServerStreamRunsMiddlewareOnceAndSkipsBuiltinHealthWatch(t *testing.T) {
	var mwCalls atomic.Int32

	authMW := func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			mwCalls.Add(1)
			tr, ok := transport.FromServerContext(ctx)
			if !ok || tr.Operation() != "/servora.test.v1.EchoStreamService/Watch" {
				return nil, kerrors.InternalServer("UNEXPECTED_OP", "unexpected operation")
			}
			if tr.RequestHeader().Get("Authorization") != "Bearer valid-token" {
				return nil, kerrors.Unauthorized("UNAUTHENTICATED", "missing or invalid token")
			}
			return next(ctx, req)
		}
	}

	srv, err := NewServer(
		WithConfig(&serverv1.Server_GRPC{
			Listen: &serverv1.Server_Listen{Addr: proto.String("127.0.0.1:0")},
		}),
		WithoutRateLimit(),
		WithMiddleware(authMW),
		WithServices(func(s *kgrpc.Server) {
			s.RegisterService(&testEchoStreamDesc, echoStreamImpl{})
		}),
	)
	if err != nil {
		t.Fatalf("NewServer error = %v", err)
	}
	ep, err := srv.Endpoint()
	if err != nil {
		t.Fatalf("Endpoint error = %v", err)
	}
	srvCtx, cancelSrv := context.WithCancel(context.Background())
	go func() { _ = srv.Start(srvCtx) }()
	t.Cleanup(func() {
		cancelSrv()
		_ = srv.Stop(context.Background())
	})

	conn, err := gogrpc.NewClient(ep.Host, gogrpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	// 1. Built-in gRPC LB /grpc.health.v1.Health/Watch must succeed without hitting route auth middleware.
	healthStream, err := grpc_health_v1.NewHealthClient(conn).Watch(t.Context(), &grpc_health_v1.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("Health.Watch open error = %v", err)
	}
	healthResp, err := healthStream.Recv()
	if err != nil || healthResp.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Fatalf("Health.Watch Recv = %v, %v", healthResp, err)
	}
	if mwCalls.Load() != 0 {
		t.Fatalf("Health.Watch triggered application middleware %d times, want 0", mwCalls.Load())
	}

	// 2. Application server stream without token -> rejected with codes.Unauthenticated.
	openEcho := func(ctx context.Context) (gogrpc.ServerStreamingClient[serverv1.Server_Listen], error) {
		cs, err := conn.NewStream(ctx, &testEchoStreamDesc.Streams[0], "/servora.test.v1.EchoStreamService/Watch")
		if err != nil {
			return nil, err
		}
		stream := &gogrpc.GenericClientStream[serverv1.Server_Listen, serverv1.Server_Listen]{ClientStream: cs}
		if err := cs.SendMsg(&serverv1.Server_Listen{Addr: proto.String("127.0.0.1:9000")}); err != nil {
			return nil, err
		}
		if err := cs.CloseSend(); err != nil {
			return nil, err
		}
		return stream, nil
	}
	deniedStream, err := openEcho(t.Context())
	if err != nil {
		t.Fatalf("openEcho(no token) error = %v", err)
	}
	if _, err := deniedStream.Recv(); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("Echo.Watch(no token) status = %v, want Unauthenticated", err)
	}

	// 3. Valid token -> middleware runs once across multiple streamed replies.
	before := mwCalls.Load()
	authedCtx := metadata.NewOutgoingContext(t.Context(), metadata.Pairs("authorization", "Bearer valid-token"))
	okStream, err := openEcho(authedCtx)
	if err != nil {
		t.Fatalf("openEcho(valid) error = %v", err)
	}
	for range 2 {
		msg, err := okStream.Recv()
		if err != nil || msg.GetAddr() != "127.0.0.1:9000" {
			t.Fatalf("Echo.Watch(valid) Recv = %v, %v", msg, err)
		}
	}
	if got := mwCalls.Load() - before; got != 1 {
		t.Fatalf("middleware invocations across 2 stream frames = %d, want 1", got)
	}
}

func writeSelfSignedPair(t *testing.T, dir string) (string, string) {
	t.Helper()

	privKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}

	tpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "servora.test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"servora.test"},
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &privKey.PublicKey, privKey)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyDER, err := x509.MarshalECPrivateKey(privKey)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	certPath := filepath.Join(dir, "server-cert.pem")
	keyPath := filepath.Join(dir, "server-key.pem")
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatalf("write cert file: %v", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	return certPath, keyPath
}

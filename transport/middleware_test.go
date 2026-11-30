package transport_test

import (
	"context"
	"log/slog"
	"net/http"
	"reflect"
	"testing"

	corev1 "github.com/Servora-Kit/servora/api/gen/go/servora/core/v1"
	"github.com/Servora-Kit/servora/obs/metrics"
	"github.com/Servora-Kit/servora/transport"
	"github.com/go-kratos/kratos/v3/middleware"
	ktransport "github.com/go-kratos/kratos/v3/transport"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/protobuf/types/known/emptypb"
)

type stubHeader map[string][]string

func (h stubHeader) Get(key string) string      { return http.Header(h).Get(key) }
func (h stubHeader) Set(key, val string)        { http.Header(h).Set(key, val) }
func (h stubHeader) Add(key, val string)        { http.Header(h).Add(key, val) }
func (h stubHeader) Values(key string) []string { return http.Header(h).Values(key) }
func (h stubHeader) Keys() []string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	return keys
}

type stubTransporter struct{}

func (stubTransporter) Kind() ktransport.Kind            { return ktransport.KindGRPC }
func (stubTransporter) Endpoint() string                 { return "grpc://127.0.0.1:10001" }
func (stubTransporter) Operation() string                { return "/test.v1.Demo/Ping" }
func (stubTransporter) RequestHeader() ktransport.Header { return make(stubHeader) }
func (stubTransporter) ReplyHeader() ktransport.Header   { return make(stubHeader) }

func testMetrics() *metrics.Metrics {
	meter := noop.NewMeterProvider().Meter("test")
	serverReq, _ := meter.Int64Counter("server_req")
	serverSec, _ := meter.Float64Histogram("server_sec")
	clientReq, _ := meter.Int64Counter("client_req")
	clientSec, _ := meter.Float64Histogram("client_sec")
	return &metrics.Metrics{
		ServerRequests: serverReq,
		ServerSeconds:  serverSec,
		ClientRequests: clientReq,
		ClientSeconds:  clientSec,
		Handler:        http.NotFoundHandler(),
	}
}

func TestServerMiddleware_OrderAndToggles(t *testing.T) {
	obs := &corev1.Observability{Trace: &corev1.Trace{Endpoint: "http://otel:4317"}}
	mtc := testMetrics()

	var order []string
	tag := func(name string) middleware.Middleware {
		return func(next middleware.Handler) middleware.Handler {
			return func(ctx context.Context, req any) (any, error) {
				order = append(order, name)
				return next(ctx, req)
			}
		}
	}

	full := transport.ServerMiddleware(obs, mtc, slog.Default(), true, tag("authn"), nil, tag("authz"))
	if len(full) != 8 {
		t.Fatalf("full server middleware count = %d, want 8", len(full))
	}

	h := middleware.Chain(full...)(func(_ context.Context, req any) (any, error) {
		order = append(order, "handler")
		return req, nil
	})
	srvCtx := ktransport.NewServerContext(context.Background(), stubTransporter{})
	if _, err := h(srvCtx, &emptypb.Empty{}); err != nil {
		t.Fatalf("execute server chain: %v", err)
	}
	if want := []string{"authn", "authz", "handler"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("execution order = %v, want %v", order, want)
	}

	minimal := transport.ServerMiddleware(nil, nil, nil, false)
	if len(minimal) != 3 {
		t.Fatalf("minimal server middleware count = %d, want 3 (recovery, logging, validate)", len(minimal))
	}
}

func TestClientMiddleware_OrderAndToggles(t *testing.T) {
	obs := &corev1.Observability{Trace: &corev1.Trace{Endpoint: "http://otel:4317"}}
	mtc := testMetrics()

	var called bool
	extra := func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			called = true
			return next(ctx, req)
		}
	}

	full := transport.ClientMiddleware(obs, mtc, slog.Default(), true, extra)
	if len(full) != 6 {
		t.Fatalf("full client middleware count = %d, want 6", len(full))
	}
	h := middleware.Chain(full...)(func(_ context.Context, req any) (any, error) {
		return req, nil
	})
	cliCtx := ktransport.NewClientContext(context.Background(), stubTransporter{})
	if _, err := h(cliCtx, &emptypb.Empty{}); err != nil {
		t.Fatalf("execute client chain: %v", err)
	}
	if !called {
		t.Fatal("expected appended client middleware to execute")
	}

	minimal := transport.ClientMiddleware(nil, nil, nil, false)
	if len(minimal) != 2 {
		t.Fatalf("minimal client middleware count = %d, want 2 (recovery, logging)", len(minimal))
	}
}

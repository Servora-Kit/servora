package grpc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	clientv1 "github.com/Servora-Kit/servora/api/go/servora/transport/client/v1"
	"github.com/Servora-Kit/servora/obs/metrics"
	"github.com/Servora-Kit/servora/transport"
	"github.com/Servora-Kit/servora/transport/internal/endpoint"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/registry"
	kgrpc "github.com/go-kratos/kratos/v3/transport/grpc"
	gogrpc "google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
)

const Type = "grpc"

// ErrClosed 表示 Dialer 已关闭，拒绝继续建立或返回连接。
var ErrClosed = errors.New("grpc dialer is closed")

type Option func(*dialerOptions)

type dialerOptions struct {
	cfg                   *clientv1.Client
	discovery             registry.Discovery
	obs                   *obsv1.Observability
	metrics               *metrics.Metrics
	logger                *slog.Logger
	disableCircuitBreaker bool
	middleware            []middleware.Middleware
}

func WithConfig(cfg *clientv1.Client) Option {
	return func(o *dialerOptions) {
		o.cfg = cfg
	}
}

func WithDiscovery(discovery registry.Discovery) Option {
	return func(o *dialerOptions) {
		o.discovery = discovery
	}
}

func WithObservability(obs *obsv1.Observability, m *metrics.Metrics, l *slog.Logger) Option {
	return func(o *dialerOptions) {
		o.obs = obs
		o.metrics = m
		o.logger = l
	}
}

func WithoutCircuitBreaker() Option {
	return func(o *dialerOptions) {
		o.disableCircuitBreaker = true
	}
}

func WithMiddleware(mw ...middleware.Middleware) Option {
	return func(o *dialerOptions) {
		o.middleware = slices.Clone(mw)
	}
}

// Dialer 按下游 target 复用共享 *grpc.ClientConn，并在 Close 时统一释放全部连接。
type Dialer struct {
	index      map[string]*clientv1.Client_Endpoint
	discovery  registry.Discovery
	middleware []middleware.Middleware

	mu     sync.Mutex
	closed bool
	conns  map[string]*gogrpc.ClientConn
}

func NewDialer(opts ...Option) (*Dialer, func(), error) {
	var o dialerOptions
	for _, opt := range opts {
		opt(&o)
	}

	index, err := endpoint.IndexByProtocol(o.cfg, Type)
	if err != nil {
		return nil, nil, fmt.Errorf("build grpc client config index: %w", err)
	}

	d := &Dialer{
		index:      index,
		discovery:  o.discovery,
		middleware: transport.ClientMiddleware(o.obs, o.metrics, o.logger, !o.disableCircuitBreaker, o.middleware...),
		conns:      make(map[string]*gogrpc.ClientConn),
	}
	return d, func() { _ = d.Close() }, nil
}

// Dial 返回指向 target 的共享 *grpc.ClientConn；返回的连接归 Dialer 持有，由 Dialer.Close 统一关闭。
func (d *Dialer) Dial(ctx context.Context, target string) (*gogrpc.ClientConn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, errors.New("grpc dial target is empty")
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return nil, ErrClosed
	}
	if conn := d.conns[target]; conn != nil {
		if conn.GetState() != connectivity.Shutdown {
			return conn, nil
		}
		delete(d.conns, target)
	}

	resolved, err := endpoint.ResolveClient(d.index, Type, target)
	if err != nil {
		return nil, err
	}

	opts := []kgrpc.ClientOption{
		kgrpc.WithEndpoint(resolved.Endpoint),
		kgrpc.WithTimeout(resolved.Timeout),
		kgrpc.WithMiddleware(d.middleware...),
	}
	if resolved.UseDiscovery && d.discovery != nil {
		opts = append(opts, kgrpc.WithDiscovery(d.discovery))
	}
	if resolved.TLSConfig != nil {
		opts = append(opts, kgrpc.WithTLSConfig(resolved.TLSConfig))
	}

	conn, err := kgrpc.NewClient(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("create grpc client for %s: %w", target, err)
	}
	d.conns[target] = conn
	return conn, nil
}

// Close 幂等关闭 Dialer 持有的全部共享连接。
func (d *Dialer) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	conns := d.conns
	d.conns = nil
	d.mu.Unlock()

	var errs []error
	for _, conn := range conns {
		if conn.GetState() != connectivity.Shutdown {
			errs = append(errs, conn.Close())
		}
	}
	return errors.Join(errs...)
}

// DialClient 通过 dialer 拨号连接 serviceName 并构造强类型 Protobuf gRPC 客户端。
func DialClient[T any](
	dialer *Dialer,
	serviceName string,
	newClient func(gogrpc.ClientConnInterface) T,
) (T, error) {
	var zero T
	if dialer == nil {
		return zero, fmt.Errorf("dial %s: grpc dialer is nil", serviceName)
	}
	if newClient == nil {
		return zero, fmt.Errorf("dial %s: grpc client constructor is nil", serviceName)
	}
	conn, err := dialer.Dial(context.Background(), serviceName)
	if err != nil {
		return zero, err
	}
	return newClient(conn), nil
}

package http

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
	_ "github.com/go-kratos/kratos/contrib/encoding/json/v3"
	_ "github.com/go-kratos/kratos/v3/encoding/protojson"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/registry"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

const Type = "http"

// ErrClosed 表示 Dialer 已关闭，拒绝继续建立或返回客户端。
var ErrClosed = errors.New("http dialer is closed")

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

// Dialer 按下游 target 复用共享 *khttp.Client，并在 Close 时统一释放全部客户端。
type Dialer struct {
	index      map[string]*clientv1.Client_Endpoint
	discovery  registry.Discovery
	middleware []middleware.Middleware
	bgCtx      context.Context
	bgCancel   context.CancelFunc

	mu      sync.Mutex
	closed  bool
	clients map[string]*khttp.Client
}

func NewDialer(opts ...Option) (*Dialer, func(), error) {
	var o dialerOptions
	for _, opt := range opts {
		opt(&o)
	}

	index, err := endpoint.IndexByProtocol(o.cfg, Type)
	if err != nil {
		return nil, nil, fmt.Errorf("build http client config index: %w", err)
	}

	bgCtx, bgCancel := context.WithCancel(context.Background())
	d := &Dialer{
		index:      index,
		discovery:  o.discovery,
		middleware: transport.ClientMiddleware(o.obs, o.metrics, o.logger, !o.disableCircuitBreaker, o.middleware...),
		bgCtx:      bgCtx,
		bgCancel:   bgCancel,
		clients:    make(map[string]*khttp.Client),
	}
	return d, func() { _ = d.Close() }, nil
}

// Dial 返回指向 target 的共享 *khttp.Client；返回的客户端归 Dialer 持有，由 Dialer.Close 统一关闭。
func (d *Dialer) Dial(ctx context.Context, target string) (*khttp.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, errors.New("http dial target is empty")
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return nil, ErrClosed
	}
	if client := d.clients[target]; client != nil {
		return client, nil
	}

	resolved, err := endpoint.ResolveClient(d.index, Type, target)
	if err != nil {
		return nil, err
	}

	opts := []khttp.ClientOption{
		khttp.WithEndpoint(resolved.Endpoint),
		khttp.WithTimeout(resolved.Timeout),
		khttp.WithMiddleware(d.middleware...),
	}
	if resolved.UseDiscovery && d.discovery != nil {
		opts = append(opts, khttp.WithDiscovery(d.discovery))
	}
	if resolved.TLSConfig != nil {
		opts = append(opts, khttp.WithTLSConfig(resolved.TLSConfig))
	}

	client, err := khttp.NewClient(d.bgCtx, opts...)
	if err != nil {
		return nil, fmt.Errorf("create http client for %s: %w", target, err)
	}
	d.clients[target] = client
	return client, nil
}

// Close 幂等关闭 Dialer 持有的全部共享客户端及其后台发现上下文。
func (d *Dialer) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	d.bgCancel()
	clients := d.clients
	d.clients = nil
	d.mu.Unlock()

	var errs []error
	for _, client := range clients {
		errs = append(errs, client.Close())
	}
	return errors.Join(errs...)
}

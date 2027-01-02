package http

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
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

// StreamHandler 消费成功建立（2xx）的 HTTP 流式响应体；函数返回后底层 Body 与连接自动释放。
type StreamHandler func(ctx context.Context, body io.Reader) error

type streamReply struct {
	consume StreamHandler
}

// Dialer 按下游 target 复用共享 *khttp.Client，并在 Close 时统一释放全部客户端。
type Dialer struct {
	index      map[string]*clientv1.Client_Endpoint
	discovery  registry.Discovery
	middleware []middleware.Middleware
	bgCtx      context.Context
	bgCancel   context.CancelFunc

	mu            sync.Mutex
	closed        bool
	clients       map[string]*khttp.Client
	streamClients map[string]*khttp.Client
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
		index:         index,
		discovery:     o.discovery,
		middleware:    transport.ClientMiddleware(o.obs, o.metrics, o.logger, !o.disableCircuitBreaker, o.middleware...),
		bgCtx:         bgCtx,
		bgCancel:      bgCancel,
		clients:       make(map[string]*khttp.Client),
		streamClients: make(map[string]*khttp.Client),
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

// InvokeStream 复用与 Dial 相同的端点配置、TLS、服务发现、客户端中间件链与非 2xx 错误解码发起流式 HTTP 请求。
//
// TODO(kratos-upstream): 待上游 Kratos 合入客户端流式响应 / Do 中间件与首包超时增强 PR 后，切换为 Kratos 原生流式调用并移除 streamClients 过渡桥接。
func (d *Dialer) InvokeStream(
	ctx context.Context,
	target, method, path string,
	args any,
	consume StreamHandler,
	opts ...khttp.CallOption,
) error {
	if consume == nil {
		return errors.New("http stream handler is nil")
	}
	client, err := d.dialStream(ctx, target)
	if err != nil {
		return err
	}
	return client.Invoke(ctx, method, path, args, &streamReply{consume: consume}, opts...)
}

func (d *Dialer) dialStream(ctx context.Context, target string) (*khttp.Client, error) {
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
	if client := d.streamClients[target]; client != nil {
		return client, nil
	}

	resolved, err := endpoint.ResolveClient(d.index, Type, target)
	if err != nil {
		return nil, err
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = resolved.Timeout

	opts := []khttp.ClientOption{
		khttp.WithEndpoint(resolved.Endpoint),
		khttp.WithTimeout(0),
		khttp.WithTransport(tr),
		khttp.WithMiddleware(d.middleware...),
		khttp.WithResponseDecoder(func(ctx context.Context, res *http.Response, out any) error {
			if sr, ok := out.(*streamReply); ok {
				return sr.consume(ctx, res.Body)
			}
			return khttp.DefaultResponseDecoder(ctx, res, out)
		}),
	}
	if resolved.UseDiscovery && d.discovery != nil {
		opts = append(opts, khttp.WithDiscovery(d.discovery))
	}
	if resolved.TLSConfig != nil {
		opts = append(opts, khttp.WithTLSConfig(resolved.TLSConfig))
	}

	client, err := khttp.NewClient(d.bgCtx, opts...)
	if err != nil {
		return nil, fmt.Errorf("create stream http client for %s: %w", target, err)
	}
	d.streamClients[target] = client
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
	streamClients := d.streamClients
	d.clients = nil
	d.streamClients = nil
	d.mu.Unlock()

	var errs []error
	for _, client := range clients {
		errs = append(errs, client.Close())
	}
	for _, client := range streamClients {
		errs = append(errs, client.Close())
	}
	return errors.Join(errs...)
}

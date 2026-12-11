// Package etcd 提供基于 Etcd v3 的远端配置中心 Source 与显式驱动注入选项。
package etcd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	etcdcfgv1 "github.com/Servora-Kit/servora/api/go/servora/config/etcd/v1"
	svrconfig "github.com/Servora-Kit/servora/config"
	infraetcd "github.com/Servora-Kit/servora/infra/etcd"
	kconfig "github.com/go-kratos/kratos/v3/config"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/protobuf/proto"
)

// Name 是 YAML source.<Name> 对应的固定驱动名称。
const Name = "etcd"

// Option 配置编程式构造的 Etcd 配置源。
type Option func(*options)

type options struct {
	ctx        context.Context
	path       string
	prefix     bool
	ownsClient bool
}

// WithContext 指定底层 Etcd 请求与 Watch 使用的基础上下文。
func WithContext(ctx context.Context) Option {
	return func(o *options) {
		o.ctx = ctx
	}
}

// WithPath 指定 Etcd KV 配置键路径或前缀。
func WithPath(p string) Option {
	return func(o *options) {
		o.path = p
	}
}

// WithPrefix 指定是否按前缀批量加载与监听多个配置键。
func WithPrefix(prefix bool) Option {
	return func(o *options) {
		o.prefix = prefix
	}
}

type source struct {
	client    *clientv3.Client
	options   *options
	closeOnce sync.Once
	closeErr  error
}

// Driver 返回供 config.WithRemoteSource / bootstrap.WithConfigSource 使用的显式驱动定义。
func Driver() svrconfig.SourceDriver {
	return svrconfig.SourceDriver{
		Name: Name,
		Build: func(val kconfig.Value) (kconfig.Source, error) {
			cfg := &etcdcfgv1.Source{}
			if err := val.Scan(cfg); err != nil {
				return nil, err
			}
			return NewSource(cfg)
		},
	}
}

// NewSource 从 Proto 配置校验并创建 Etcd 远端配置源；当 enable 显式为 false 时返回 (nil, nil)。
func NewSource(cfg *etcdcfgv1.Source) (kconfig.Source, error) {
	if cfg == nil {
		return nil, errors.New("config/etcd: config is nil")
	}
	if cfg.Enable != nil && !*cfg.Enable {
		return nil, nil
	}
	cloned := proto.Clone(cfg).(*etcdcfgv1.Source)
	if err := cloned.Apply(); err != nil {
		return nil, fmt.Errorf("config/etcd: config: %w", err)
	}

	client, err := infraetcd.NewClient(cloned.GetClient())
	if err != nil {
		return nil, fmt.Errorf("config/etcd: %w", err)
	}

	src, err := New(client, WithPath(cloned.GetKey()), WithPrefix(cloned.GetPrefix()))
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	src.(*source).options.ownsClient = true
	return src, nil
}

// New 基于外部提供的 *clientv3.Client 构造 Etcd 配置源（借用客户端，Close 不关闭外部 client）。
func New(client *clientv3.Client, opts ...Option) (kconfig.Source, error) {
	if client == nil {
		return nil, errors.New("config/etcd: client is nil")
	}
	o := &options{
		ctx: context.Background(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	if strings.TrimSpace(o.path) == "" {
		return nil, errors.New("config/etcd: path is empty")
	}
	return &source{
		client:  client,
		options: o,
	}, nil
}

func (s *source) Load() ([]*kconfig.KeyValue, error) {
	var opts []clientv3.OpOption
	if s.options.prefix {
		opts = append(opts, clientv3.WithPrefix())
	}
	rsp, err := s.client.Get(s.options.ctx, s.options.path, opts...)
	if err != nil {
		return nil, err
	}

	kvs := make([]*kconfig.KeyValue, 0, len(rsp.Kvs))
	for _, item := range rsp.Kvs {
		k := string(item.Key)
		format := strings.TrimPrefix(filepath.Ext(k), ".")
		if format == "" {
			format = "yaml"
		}
		kvs = append(kvs, &kconfig.KeyValue{
			Key:    k,
			Value:  item.Value,
			Format: format,
		})
	}
	return kvs, nil
}

func (s *source) Watch() (kconfig.Watcher, error) {
	ctx, cancel := context.WithCancel(s.options.ctx)
	var opts []clientv3.OpOption
	if s.options.prefix {
		opts = append(opts, clientv3.WithPrefix())
	}
	return &watcher{
		source: s,
		ch:     s.client.Watch(ctx, s.options.path, opts...),
		ctx:    ctx,
		cancel: cancel,
	}, nil
}

func (s *source) Close() error {
	s.closeOnce.Do(func() {
		if s.options.ownsClient {
			s.closeErr = s.client.Close()
		}
	})
	return s.closeErr
}

type watcher struct {
	source   *source
	ch       clientv3.WatchChan
	ctx      context.Context
	cancel   context.CancelFunc
	stopOnce sync.Once
}

func (w *watcher) Next() ([]*kconfig.KeyValue, error) {
	select {
	case resp, ok := <-w.ch:
		if !ok {
			if err := w.ctx.Err(); err != nil {
				return nil, err
			}
			return nil, context.Canceled
		}
		if err := resp.Err(); err != nil {
			return nil, err
		}
		return w.source.Load()
	case <-w.ctx.Done():
		return nil, w.ctx.Err()
	}
}

func (w *watcher) Stop() error {
	w.stopOnce.Do(w.cancel)
	return nil
}

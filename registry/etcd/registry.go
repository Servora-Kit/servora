// Package etcd 提供基于 Etcd v3 租约心跳的服务注册与发现合一驱动。
package etcd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	etcdregv1 "github.com/Servora-Kit/servora/api/go/servora/registry/etcd/v1"
	"github.com/Servora-Kit/servora/bootstrap"
	infraetcd "github.com/Servora-Kit/servora/infra/etcd"
	kconfig "github.com/go-kratos/kratos/v3/config"
	kregistry "github.com/go-kratos/kratos/v3/registry"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/protobuf/proto"
)

// Name 是 YAML registry.<Name> 对应的固定驱动名称。
const Name = "etcd"

var (
	_ kregistry.Registrar = (*Registry)(nil)
	_ kregistry.Discovery = (*Registry)(nil)
)

// Option 配置编程式构造的 Etcd 注册发现实例。
type Option func(*options)

type options struct {
	ctx       context.Context
	namespace string
	ttl       time.Duration
	maxRetry  int
}

// Context 指定心跳协程的基础上下文。
func Context(ctx context.Context) Option {
	return func(o *options) {
		o.ctx = ctx
	}
}

// Namespace 指定服务注册键前缀（如 "/microservices"）。
func Namespace(ns string) Option {
	return func(o *options) { o.namespace = ns }
}

// RegisterTTL 指定服务实例租约 TTL。
func RegisterTTL(ttl time.Duration) Option {
	return func(o *options) { o.ttl = ttl }
}

// MaxRetry 指定租约断开后的最大重连重试次数。
func MaxRetry(num int) Option {
	return func(o *options) { o.maxRetry = num }
}

// Registry 实现基于 Etcd v3 的服务注册与服务发现。
type Registry struct {
	opts       *options
	client     *clientv3.Client
	kv         clientv3.KV
	ownsClient bool

	mu        sync.Mutex
	lease     clientv3.Lease
	ctxMap    map[string]*serviceCancel
	closeOnce sync.Once
	closeErr  error
}

type serviceCancel struct {
	service *kregistry.ServiceInstance
	cancel  context.CancelFunc
}

// Driver 返回供 bootstrap.WithRegistry 使用的显式驱动定义。
func Driver() bootstrap.RegistryDriver {
	return bootstrap.RegistryDriver{
		Name: Name,
		Build: func(_ bootstrap.RegistryContext, val kconfig.Value) (*bootstrap.RegistryInstance, error) {
			cfg := &etcdregv1.Registry{}
			if err := val.Scan(cfg); err != nil {
				return nil, err
			}
			r, err := NewFromConfig(cfg)
			if err != nil || r == nil {
				return nil, err
			}
			return &bootstrap.RegistryInstance{
				Registrar: r,
				Discovery: r,
				Close:     r.Close,
			}, nil
		},
	}
}

// NewFromConfig 从 Proto 配置校验并创建 Etcd 注册发现实例；当 enable 显式为 false 时返回 (nil, nil)。
func NewFromConfig(cfg *etcdregv1.Registry) (*Registry, error) {
	if cfg == nil {
		return nil, errors.New("registry/etcd: config is nil")
	}
	if cfg.Enable != nil && !*cfg.Enable {
		return nil, nil
	}
	cloned := proto.Clone(cfg).(*etcdregv1.Registry)
	if err := cloned.Apply(); err != nil {
		return nil, fmt.Errorf("registry/etcd: config: %w", err)
	}

	client, err := infraetcd.NewClient(cloned.GetClient())
	if err != nil {
		return nil, fmt.Errorf("registry/etcd: %w", err)
	}

	r := New(
		client,
		Namespace(cloned.GetNamespace()),
		RegisterTTL(cloned.GetTtl().AsDuration()),
		MaxRetry(int(cloned.GetMaxRetry())),
	)
	r.ownsClient = true
	return r, nil
}

// New 基于外部 *clientv3.Client 创建 Etcd 注册发现实例（借用客户端，Close 不关闭外部 client）。
func New(client *clientv3.Client, opts ...Option) *Registry {
	op := &options{
		ctx:       context.Background(),
		namespace: "/microservices",
		ttl:       15 * time.Second,
		maxRetry:  5,
	}
	for _, o := range opts {
		if o != nil {
			o(op)
		}
	}
	return &Registry{
		opts:   op,
		client: client,
		kv:     clientv3.NewKV(client),
		ctxMap: make(map[string]*serviceCancel),
	}
}

// Register 注册服务实例并启动后台租约续期协程。
func (r *Registry) Register(ctx context.Context, service *kregistry.ServiceInstance) error {
	key := r.registerKey(service)
	value, err := marshal(service)
	if err != nil {
		return err
	}

	r.mu.Lock()
	if prev, ok := r.ctxMap[key]; ok {
		prev.cancel()
		delete(r.ctxMap, key)
	}
	if r.lease != nil {
		_ = r.lease.Close()
	}
	lease := clientv3.NewLease(r.client)
	r.lease = lease
	r.mu.Unlock()

	leaseID, err := r.registerWithKV(ctx, lease, key, value)
	if err != nil {
		return err
	}

	hctx, cancel := context.WithCancel(r.opts.ctx)
	r.mu.Lock()
	r.ctxMap[key] = &serviceCancel{
		service: service,
		cancel:  cancel,
	}
	r.mu.Unlock()

	go r.heartBeat(hctx, lease, leaseID, key, value)
	return nil
}

func (r *Registry) registerKey(service *kregistry.ServiceInstance) string {
	return fmt.Sprintf("%s/%s/%s", r.opts.namespace, service.Name, service.ID)
}

// Deregister 停止心跳协程并从 Etcd 删除服务实例键。
func (r *Registry) Deregister(ctx context.Context, service *kregistry.ServiceInstance) error {
	key := r.registerKey(service)

	r.mu.Lock()
	if sc, ok := r.ctxMap[key]; ok {
		sc.cancel()
		delete(r.ctxMap, key)
	}
	lease := r.lease
	r.lease = nil
	r.mu.Unlock()

	defer func() {
		if lease != nil {
			_ = lease.Close()
		}
	}()
	_, err := r.client.Delete(ctx, key)
	return err
}

// GetService 按服务名查询当前在线的服务实例列表。
func (r *Registry) GetService(ctx context.Context, name string) ([]*kregistry.ServiceInstance, error) {
	key := r.serviceKey(name)
	resp, err := r.kv.Get(ctx, key, clientv3.WithPrefix())
	if err != nil {
		return nil, err
	}
	items := make([]*kregistry.ServiceInstance, 0, len(resp.Kvs))
	for _, kv := range resp.Kvs {
		si, err := unmarshal(kv.Value)
		if err != nil {
			return nil, err
		}
		if si.Name != name {
			continue
		}
		items = append(items, si)
	}
	return items, nil
}

func (r *Registry) serviceKey(name string) string {
	return fmt.Sprintf("%s/%s", r.opts.namespace, name)
}

// Watch 按服务名订阅实例变更。
func (r *Registry) Watch(ctx context.Context, name string) (kregistry.Watcher, error) {
	return newWatcher(ctx, r.serviceKey(name), name, r.client)
}

// Close 停止全部心跳协程、释放租约，并在自持客户端时关闭底层 Etcd 连接。
func (r *Registry) Close(context.Context) error {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		for k, sc := range r.ctxMap {
			sc.cancel()
			delete(r.ctxMap, k)
		}
		lease := r.lease
		r.lease = nil
		r.mu.Unlock()

		var leaseErr, clientErr error
		if lease != nil {
			leaseErr = lease.Close()
		}
		if r.ownsClient && r.client != nil {
			clientErr = r.client.Close()
		}
		r.closeErr = errors.Join(leaseErr, clientErr)
	})
	return r.closeErr
}

func (r *Registry) registerWithKV(ctx context.Context, lease clientv3.Lease, key, value string) (clientv3.LeaseID, error) {
	grant, err := lease.Grant(ctx, int64(r.opts.ttl.Seconds()))
	if err != nil {
		return 0, err
	}
	_, err = r.client.Put(ctx, key, value, clientv3.WithLease(grant.ID))
	if err != nil {
		return 0, err
	}
	return grant.ID, nil
}

func (r *Registry) heartBeat(ctx context.Context, lease clientv3.Lease, leaseID clientv3.LeaseID, key, value string) {
	curLeaseID := leaseID
	kac, err := r.client.KeepAlive(ctx, leaseID)
	if err != nil {
		curLeaseID = 0
	}

	for {
		if curLeaseID == 0 {
			var retreat []int
			for retryCnt := 0; retryCnt < r.opts.maxRetry; retryCnt++ {
				if ctx.Err() != nil {
					return
				}
				idChan := make(chan clientv3.LeaseID, 1)
				retryChan := make(chan struct{}, 1)
				cancelCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				go func() {
					defer cancel()
					id, registerErr := r.registerWithKV(cancelCtx, lease, key, value)
					if registerErr != nil {
						retryChan <- struct{}{}
					} else {
						idChan <- id
					}
				}()

				select {
				case <-cancelCtx.Done():
					cancel()
					continue
				case <-retryChan:
					continue
				case curLeaseID = <-idChan:
				}

				kac, err = r.client.KeepAlive(ctx, curLeaseID)
				if err == nil {
					break
				}
				retreat = append(retreat, 1<<retryCnt)
				waitDur := time.Duration(retreat[rand.IntN(len(retreat))]) * time.Second
				select {
				case <-time.After(waitDur):
				case <-ctx.Done():
					return
				}
			}
			if kac == nil {
				return
			}
			if _, ok := <-kac; !ok {
				return
			}
		}

		select {
		case _, ok := <-kac:
			if !ok {
				if ctx.Err() != nil {
					return
				}
				curLeaseID = 0
				continue
			}
		case <-ctx.Done():
			return
		}
	}
}

func marshal(si *kregistry.ServiceInstance) (string, error) {
	data, err := json.Marshal(si, json.Deterministic(true), json.FormatNilMapAsNull(true), json.FormatNilSliceAsNull(true))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func unmarshal(data []byte) (si *kregistry.ServiceInstance, err error) {
	err = json.Unmarshal(data, &si)
	return
}

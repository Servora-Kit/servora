// Package nacos 提供基于 Nacos v2 NamingClient 的服务注册与发现合一驱动。
package nacos

import (
	"context"
	"errors"
	"fmt"
	"sync"

	nacosregv1 "github.com/Servora-Kit/servora/api/go/servora/registry/nacos/v1"
	"github.com/Servora-Kit/servora/bootstrap"
	infranacos "github.com/Servora-Kit/servora/infra/nacos"
	knacos "github.com/go-kratos/kratos/contrib/registry/nacos/v3"
	kconfig "github.com/go-kratos/kratos/v3/config"
	kregistry "github.com/go-kratos/kratos/v3/registry"
	"github.com/nacos-group/nacos-sdk-go/v2/clients/naming_client"
	"google.golang.org/protobuf/proto"
)

// Name 是 YAML registry.<Name> 对应的固定驱动名称。
const Name = "nacos"

var (
	_ kregistry.Registrar = (*Registry)(nil)
	_ kregistry.Discovery = (*Registry)(nil)
)

// Registry 包装 Nacos v2 服务注册与发现客户端及连接关闭句柄。
type Registry struct {
	*knacos.Registry
	client     naming_client.INamingClient
	ownsClient bool
	closeOnce  sync.Once
}

// Driver 返回供 bootstrap.WithRegistry 使用的显式驱动定义。
func Driver() bootstrap.RegistryDriver {
	return bootstrap.RegistryDriver{
		Name: Name,
		Build: func(_ bootstrap.RegistryContext, val kconfig.Value) (*bootstrap.RegistryInstance, error) {
			cfg := &nacosregv1.Registry{}
			if err := val.Scan(cfg); err != nil {
				return nil, err
			}
			r, err := New(cfg)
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

// New 从 Proto 配置校验并创建 Nacos v2 注册发现实例；当 enable 显式为 false 时返回 (nil, nil)。
func New(cfg *nacosregv1.Registry) (*Registry, error) {
	if cfg == nil {
		return nil, errors.New("registry/nacos: config is nil")
	}
	if cfg.Enable != nil && !*cfg.Enable {
		return nil, nil
	}
	cloned := proto.Clone(cfg).(*nacosregv1.Registry)
	if err := cloned.Apply(); err != nil {
		return nil, fmt.Errorf("registry/nacos: config: %w", err)
	}

	client, err := infranacos.NewNamingClient(cloned.GetClient())
	if err != nil {
		return nil, fmt.Errorf("registry/nacos: %w", err)
	}

	r := NewWithClient(
		client,
		knacos.WithGroup(cloned.GetGroup()),
		knacos.WithCluster(cloned.GetCluster()),
		knacos.WithWeight(cloned.GetWeight()),
	)
	r.ownsClient = true
	return r, nil
}

// NewWithClient 基于外部 INamingClient 创建 Nacos 注册发现实例（借用客户端，Close 不关闭外部 client）。
func NewWithClient(client naming_client.INamingClient, opts ...knacos.Option) *Registry {
	return &Registry{
		Registry: knacos.New(client, opts...),
		client:   client,
	}
}

// Close 幂等关闭由 New 自建的底层 Nacos NamingClient 连接。
func (r *Registry) Close(context.Context) error {
	r.closeOnce.Do(func() {
		if r.ownsClient && r.client != nil {
			r.client.CloseClient()
		}
	})
	return nil
}

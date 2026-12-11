// Package consul 提供基于 Consul Agent 的服务注册与发现合一驱动。
package consul

import (
	"errors"
	"fmt"

	consulregv1 "github.com/Servora-Kit/servora/api/go/servora/registry/consul/v1"
	"github.com/Servora-Kit/servora/bootstrap"
	infraconsul "github.com/Servora-Kit/servora/infra/consul"
	kconsul "github.com/go-kratos/kratos/contrib/registry/consul/v3"
	kconfig "github.com/go-kratos/kratos/v3/config"
	kregistry "github.com/go-kratos/kratos/v3/registry"
	"google.golang.org/protobuf/proto"
)

// Name 是 YAML registry.<Name> 对应的固定驱动名称。
const Name = "consul"

var (
	_ kregistry.Registrar = (*Registry)(nil)
	_ kregistry.Discovery = (*Registry)(nil)
)

// Registry 包装 Consul 服务注册与发现客户端。
type Registry struct {
	*kconsul.Registry
}

// Driver 返回供 bootstrap.WithRegistry 使用的显式驱动定义。
func Driver() bootstrap.RegistryDriver {
	return bootstrap.RegistryDriver{
		Name: Name,
		Build: func(_ bootstrap.RegistryContext, val kconfig.Value) (*bootstrap.RegistryInstance, error) {
			cfg := &consulregv1.Registry{}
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
			}, nil
		},
	}
}

// New 从 Proto 配置校验并创建 Consul 注册发现实例；当 enable 显式为 false 时返回 (nil, nil)。
func New(cfg *consulregv1.Registry) (*Registry, error) {
	if cfg == nil {
		return nil, errors.New("registry/consul: config is nil")
	}
	if cfg.Enable != nil && !*cfg.Enable {
		return nil, nil
	}
	cloned := proto.Clone(cfg).(*consulregv1.Registry)
	if err := cloned.Apply(); err != nil {
		return nil, fmt.Errorf("registry/consul: config: %w", err)
	}

	client, err := infraconsul.NewClient(cloned.GetClient())
	if err != nil {
		return nil, fmt.Errorf("registry/consul: %w", err)
	}

	opts := []kconsul.Option{
		kconsul.WithHealthCheck(cloned.GetHealthCheck()),
	}
	if tags := cloned.GetTags(); len(tags) > 0 {
		opts = append(opts, kconsul.WithTags(tags))
	}
	return &Registry{Registry: kconsul.New(client, opts...)}, nil
}

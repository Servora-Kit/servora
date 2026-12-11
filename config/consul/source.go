// Package consul 提供基于 Consul KV 的远端配置中心 Source 与显式驱动注入选项。
package consul

import (
	"errors"
	"fmt"

	consulcfgv1 "github.com/Servora-Kit/servora/api/go/servora/config/consul/v1"
	svrconfig "github.com/Servora-Kit/servora/config"
	infraconsul "github.com/Servora-Kit/servora/infra/consul"
	kconsul "github.com/go-kratos/kratos/contrib/config/consul/v3"
	kconfig "github.com/go-kratos/kratos/v3/config"
	"google.golang.org/protobuf/proto"
)

// Name 是 YAML source.<Name> 对应的固定驱动名称。
const Name = "consul"

// Driver 返回供 config.WithRemoteSource / bootstrap.WithConfigSource 使用的显式驱动定义。
func Driver() svrconfig.SourceDriver {
	return svrconfig.SourceDriver{
		Name: Name,
		Build: func(val kconfig.Value) (kconfig.Source, error) {
			cfg := &consulcfgv1.Source{}
			if err := val.Scan(cfg); err != nil {
				return nil, err
			}
			return NewSource(cfg)
		},
	}
}

// NewSource 从 Proto 配置校验并创建 Consul 远端配置源；当 enable 显式为 false 时返回 (nil, nil)。
func NewSource(cfg *consulcfgv1.Source) (kconfig.Source, error) {
	if cfg == nil {
		return nil, errors.New("config/consul: config is nil")
	}
	if cfg.Enable != nil && !*cfg.Enable {
		return nil, nil
	}
	cloned := proto.Clone(cfg).(*consulcfgv1.Source)
	if err := cloned.Apply(); err != nil {
		return nil, fmt.Errorf("config/consul: config: %w", err)
	}

	client, err := infraconsul.NewClient(cloned.GetClient())
	if err != nil {
		return nil, fmt.Errorf("config/consul: %w", err)
	}

	src, err := kconsul.New(client, kconsul.WithPath(cloned.GetKey()))
	if err != nil {
		return nil, fmt.Errorf("config/consul: create source: %w", err)
	}
	return src, nil
}

// Package nacos 提供基于 Nacos v2 SDK 的共享参数转换、配置客户端与命名服务客户端构造封装。
package nacos

import (
	"errors"
	"fmt"

	nacosv1 "github.com/Servora-Kit/servora/api/go/servora/infra/nacos/v1"
	"github.com/nacos-group/nacos-sdk-go/v2/clients"
	"github.com/nacos-group/nacos-sdk-go/v2/clients/config_client"
	"github.com/nacos-group/nacos-sdk-go/v2/clients/naming_client"
	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	"google.golang.org/protobuf/proto"
)

// BuildClientParam 校验并转换 Nacos 连接配置为 v2 SDK NacosClientParam。
func BuildClientParam(cfg *nacosv1.Nacos) (vo.NacosClientParam, error) {
	if cfg == nil {
		return vo.NacosClientParam{}, errors.New("nacos: config is nil")
	}
	cloned := proto.Clone(cfg).(*nacosv1.Nacos)
	if err := cloned.Apply(); err != nil {
		return vo.NacosClientParam{}, fmt.Errorf("nacos: config: %w", err)
	}

	timeoutMs := uint64(5000)
	if d := cloned.GetTimeout().AsDuration(); d > 0 {
		timeoutMs = uint64(d.Milliseconds())
	}

	sc := []constant.ServerConfig{
		*constant.NewServerConfig(cloned.GetAddr(), cloned.GetPort()),
	}
	cc := constant.NewClientConfig(
		constant.WithNamespaceId(cloned.GetNamespace()),
		constant.WithUsername(cloned.GetUsername()),
		constant.WithPassword(cloned.GetPassword()),
		constant.WithTimeoutMs(timeoutMs),
		constant.WithNotLoadCacheAtStart(true),
		constant.WithLogDir(cloned.GetLogDir()),
		constant.WithCacheDir(cloned.GetCacheDir()),
	)
	return vo.NacosClientParam{
		ClientConfig:  cc,
		ServerConfigs: sc,
	}, nil
}

// NewConfigClient 创建 Nacos v2 配置中心客户端。
func NewConfigClient(cfg *nacosv1.Nacos) (config_client.IConfigClient, error) {
	param, err := BuildClientParam(cfg)
	if err != nil {
		return nil, err
	}
	cli, err := clients.NewConfigClient(param)
	if err != nil {
		return nil, fmt.Errorf("nacos: create config client: %w", err)
	}
	return cli, nil
}

// NewNamingClient 创建 Nacos v2 服务注册与发现客户端。
func NewNamingClient(cfg *nacosv1.Nacos) (naming_client.INamingClient, error) {
	param, err := BuildClientParam(cfg)
	if err != nil {
		return nil, err
	}
	cli, err := clients.NewNamingClient(param)
	if err != nil {
		return nil, fmt.Errorf("nacos: create naming client: %w", err)
	}
	return cli, nil
}

// Package consul 提供基于 servora.infra.consul.v1.Consul 配置的 Consul 客户端构造封装。
package consul

import (
	"errors"
	"fmt"
	"net/http"

	consulv1 "github.com/Servora-Kit/servora/api/go/servora/infra/consul/v1"
	svrtls "github.com/Servora-Kit/servora/security/tls"
	"github.com/hashicorp/consul/api"
	"google.golang.org/protobuf/proto"
)

// NewClient 校验配置并创建 *api.Client（支持 TLS 与默认等待超时）。
func NewClient(cfg *consulv1.Consul) (*api.Client, error) {
	if cfg == nil {
		return nil, errors.New("consul: config is nil")
	}
	cloned := proto.Clone(cfg).(*consulv1.Consul)
	if err := cloned.Apply(); err != nil {
		return nil, fmt.Errorf("consul: config: %w", err)
	}

	tlsCfg, err := svrtls.BuildClientTLS(cloned.GetTls())
	if err != nil {
		return nil, fmt.Errorf("consul: tls: %w", err)
	}
	if tlsCfg != nil && cloned.GetScheme() == consulv1.Scheme_SCHEME_HTTP {
		return nil, errors.New("consul: cannot enable tls with explicit http scheme")
	}

	consulCfg := api.DefaultConfig()
	if addr := cloned.GetAddr(); addr != "" {
		consulCfg.Address = addr
	}
	switch cloned.GetScheme() {
	case consulv1.Scheme_SCHEME_HTTP:
		consulCfg.Scheme = "http"
	case consulv1.Scheme_SCHEME_HTTPS:
		consulCfg.Scheme = "https"
	default:
		if tlsCfg != nil {
			consulCfg.Scheme = "https"
		}
	}
	if token := cloned.GetToken(); token != "" {
		consulCfg.Token = token
	}
	if dc := cloned.GetDatacenter(); dc != "" {
		consulCfg.Datacenter = dc
	}
	consulCfg.WaitTime = cloned.GetTimeout().AsDuration()

	if tlsCfg != nil {
		if consulCfg.Transport == nil {
			consulCfg.Transport = http.DefaultTransport.(*http.Transport).Clone()
		} else {
			consulCfg.Transport = consulCfg.Transport.Clone()
		}
		consulCfg.Transport.TLSClientConfig = tlsCfg
		consulCfg.HttpClient = nil
	}

	client, err := api.NewClient(consulCfg)
	if err != nil {
		return nil, fmt.Errorf("consul: create client: %w", err)
	}
	return client, nil
}

package endpoint

import (
	stdtls "crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	corev1 "github.com/Servora-Kit/servora/api/gen/go/servora/core/v1"
	svrtls "github.com/Servora-Kit/servora/security/tls"
)

const defaultClientTimeout = 5 * time.Second

// ResolvedClient 表示完成默认回退、静态覆盖与 TLS 构建后的客户端拨号参数。
type ResolvedClient struct {
	Endpoint     string
	Timeout      time.Duration
	TLSConfig    *stdtls.Config
	UseDiscovery bool
}

// IndexByProtocol 按协议类型构建 service -> endpoint 配置索引。
func IndexByProtocol(clientCfg *corev1.Data_Client, protocol string) (map[string]*corev1.Data_Client_Endpoint, error) {
	services := clientCfg.GetServices()
	if len(services) == 0 {
		return nil, nil
	}

	protocol = strings.ToLower(strings.TrimSpace(protocol))
	if protocol == "" {
		return nil, errors.New("client endpoint protocol is empty")
	}

	index := make(map[string]*corev1.Data_Client_Endpoint, len(services))
	for serviceIdx, serviceCfg := range services {
		if serviceCfg == nil {
			continue
		}
		serviceName := strings.TrimSpace(serviceCfg.GetName())
		if serviceName == "" {
			return nil, fmt.Errorf("client.services[%d].name is empty", serviceIdx)
		}
		for endpointIdx, endpointCfg := range serviceCfg.GetEndpoints() {
			if endpointCfg == nil {
				continue
			}
			endpointProtocol := strings.ToLower(strings.TrimSpace(endpointCfg.GetProtocol()))
			if endpointProtocol == "" {
				return nil, fmt.Errorf("client.services[%d].endpoints[%d].protocol is empty", serviceIdx, endpointIdx)
			}
			if endpointProtocol != protocol {
				continue
			}
			if _, exists := index[serviceName]; exists {
				return nil, fmt.Errorf("duplicate client endpoint config for service=%q protocol=%q", serviceName, protocol)
			}
			index[serviceName] = endpointCfg
		}
	}

	if len(index) == 0 {
		return nil, nil
	}
	return index, nil
}

// ResolveClient 解析指定 target 的最终连接地址、超时、TLS 配置与服务发现开关。
func ResolveClient(index map[string]*corev1.Data_Client_Endpoint, protocol, target string) (ResolvedClient, error) {
	ep := "discovery:///" + target
	if strings.Contains(target, "://") {
		ep = target
	} else if protocol == "grpc" {
		if _, _, err := net.SplitHostPort(target); err == nil {
			ep = target
		}
	}

	timeout := defaultClientTimeout
	var tlsCfg *stdtls.Config

	if cfg := index[target]; cfg != nil {
		if d := cfg.GetTimeout(); d != nil && d.AsDuration() > 0 {
			timeout = d.AsDuration()
		}
		if v := strings.TrimSpace(cfg.GetEndpoint()); v != "" {
			ep = v
		}
		builtTLS, err := svrtls.BuildClientTLS(cfg.GetTls())
		if err != nil {
			return ResolvedClient{}, fmt.Errorf("build client TLS config for %s: %w", target, err)
		}
		tlsCfg = builtTLS
	}

	return ResolvedClient{
		Endpoint:     ep,
		Timeout:      timeout,
		TLSConfig:    tlsCfg,
		UseDiscovery: strings.HasPrefix(ep, "discovery:///"),
	}, nil
}

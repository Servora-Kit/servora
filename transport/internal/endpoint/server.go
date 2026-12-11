package endpoint

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	serverv1 "github.com/Servora-Kit/servora/api/go/servora/transport/server/v1"
)

// ResolveRegistry 根据基础协议名、监听地址、TLS 启用状态与 Advertise 配置组装注册中心端点 URL。
// 当 Advertise 未配置 endpoint 与 host 时返回 (nil, nil)，交由 Kratos 默认机制决定。
func ResolveRegistry(baseScheme, bindAddr string, secure bool, adv *serverv1.Server_Advertise) (*url.URL, error) {
	if raw := strings.TrimSpace(adv.GetEndpoint()); raw != "" {
		ep, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("parse registry endpoint: %w", err)
		}
		if ep.Host == "" {
			return nil, fmt.Errorf("parse registry endpoint: missing host")
		}
		return ep, nil
	}

	host := strings.TrimSpace(adv.GetHost())
	if host == "" {
		return nil, nil
	}

	_, port, err := net.SplitHostPort(strings.TrimSpace(bindAddr))
	if err != nil || port == "" {
		return nil, fmt.Errorf("parse registry bind addr: %w", err)
	}

	scheme := strings.TrimSpace(baseScheme)
	if secure {
		scheme += "s"
	}
	q := url.Values{}
	q.Set("isSecure", strconv.FormatBool(secure))

	return &url.URL{
		Scheme:   scheme,
		Host:     net.JoinHostPort(host, port),
		RawQuery: q.Encode(),
	}, nil
}

// Package etcd 提供基于 servora.infra.etcd.v1.Etcd 配置的 Etcd v3 客户端构造封装。
package etcd

import (
	"errors"
	"fmt"

	etcdv1 "github.com/Servora-Kit/servora/api/go/servora/infra/etcd/v1"
	svrtls "github.com/Servora-Kit/servora/security/tls"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/protobuf/proto"
)

// NewClient 校验配置并创建 *clientv3.Client（自动接入 TLS 配置与默认超时）。
func NewClient(cfg *etcdv1.Etcd) (*clientv3.Client, error) {
	if cfg == nil {
		return nil, errors.New("etcd: config is nil")
	}
	cloned := proto.Clone(cfg).(*etcdv1.Etcd)
	if err := cloned.Apply(); err != nil {
		return nil, fmt.Errorf("etcd: config: %w", err)
	}
	tlsCfg, err := svrtls.BuildClientTLS(cloned.GetTls())
	if err != nil {
		return nil, fmt.Errorf("etcd: tls: %w", err)
	}

	client, err := clientv3.New(clientv3.Config{
		Endpoints:   cloned.GetEndpoints(),
		Username:    cloned.GetUsername(),
		Password:    cloned.GetPassword(),
		DialTimeout: cloned.GetTimeout().AsDuration(),
		TLS:         tlsCfg,
	})
	if err != nil {
		return nil, fmt.Errorf("etcd: create client: %w", err)
	}
	return client, nil
}

// Package k8s 提供基于 Kubernetes API Informer 的服务注册与发现合一驱动（单一共享 Clientset 与生命周期回收）。
package k8s

import (
	"context"
	"fmt"
	"sync"

	k8sregv1 "github.com/Servora-Kit/servora/api/go/servora/registry/k8s/v1"
	"github.com/Servora-Kit/servora/bootstrap"
	infrak8s "github.com/Servora-Kit/servora/infra/k8s"
	kuberegistry "github.com/go-kratos/kratos/contrib/registry/kubernetes/v3"
	kconfig "github.com/go-kratos/kratos/v3/config"
	kregistry "github.com/go-kratos/kratos/v3/registry"
	"google.golang.org/protobuf/proto"
	"k8s.io/client-go/kubernetes"
)

// Name 是 YAML registry.<Name> 对应的固定驱动名称。
const Name = "k8s"

var (
	_ kregistry.Registrar = (*Registry)(nil)
	_ kregistry.Discovery = (*Registry)(nil)
)

// Registry 包装 Kubernetes 服务注册与发现实例，并提供幂等 Informer 停止回收。
type Registry struct {
	*kuberegistry.Registry
	closeOnce sync.Once
}

// Driver 返回供 bootstrap.WithRegistry 使用的显式驱动定义：
//   - enable 为 false 时保持休眠并返回 (nil, nil)；
//   - enable 为 true 时启用共享 Informer、将应用 ServiceID 设为 Pod hostname，并在 Runtime.Close LIFO 首位停止 Informer。
func Driver() bootstrap.RegistryDriver {
	return bootstrap.RegistryDriver{
		Name: Name,
		Build: func(ctx bootstrap.RegistryContext, val kconfig.Value) (*bootstrap.RegistryInstance, error) {
			cfg := &k8sregv1.Registry{}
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
				ServiceID: ctx.Hostname,
				Close:     r.Close,
			}, nil
		},
	}
}

// New 从 Proto 配置校验并创建启动后的 Kubernetes 注册发现实例；未启用时返回 (nil, nil)。
func New(cfg *k8sregv1.Registry) (*Registry, error) {
	if cfg == nil || !cfg.GetEnable() {
		return nil, nil
	}
	cloned := proto.Clone(cfg).(*k8sregv1.Registry)
	if err := cloned.Apply(); err != nil {
		return nil, fmt.Errorf("registry/k8s: config: %w", err)
	}

	clientset, err := infrak8s.NewClientset(cloned.GetClient())
	if err != nil {
		return nil, fmt.Errorf("registry/k8s: %w", err)
	}
	return NewWithClientset(clientset, infrak8s.ResolveNamespace(cloned.GetClient())), nil
}

// NewWithClientset 使用已有 *kubernetes.Clientset 与命名空间创建并启动 Kubernetes 注册发现实例。
func NewWithClientset(clientset *kubernetes.Clientset, namespace string) *Registry {
	if namespace == "" {
		namespace = infrak8s.GetCurrentNamespace()
	}
	reg := kuberegistry.NewRegistry(clientset, namespace)
	reg.Start()
	return &Registry{Registry: reg}
}

// Close 幂等停止底层 Kubernetes Informer 循环。
func (r *Registry) Close(context.Context) error {
	r.closeOnce.Do(func() {
		r.Registry.Close()
	})
	return nil
}

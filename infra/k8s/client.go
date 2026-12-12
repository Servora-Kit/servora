// Package k8s 提供 Kubernetes REST 配置、Clientset 与 Pod 运行环境检测封装。
package k8s

import (
	"errors"
	"fmt"
	"os"
	"strings"

	k8sv1 "github.com/Servora-Kit/servora/api/go/servora/infra/k8s/v1"
	"google.golang.org/protobuf/proto"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	// DefaultQPS 是默认注入到 Kubernetes REST 配置的客户端每秒请求速率上限。
	DefaultQPS float32 = 50
	// DefaultBurst 是默认注入到 Kubernetes REST 配置的客户端突发请求上限。
	DefaultBurst = 100

	serviceAccountNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
)

type clientOptions struct {
	qps        float32
	burst      int
	userAgent  string
	restConfig *rest.Config
}

// Option 定制 Kubernetes REST 配置与客户端构造行为。
type Option func(*clientOptions)

// WithQPS 覆盖 REST 配置的客户端 QPS 与 Burst 限流参数。
func WithQPS(qps float32, burst int) Option {
	return func(o *clientOptions) {
		o.qps = qps
		o.burst = burst
	}
}

// WithUserAgent 为 REST 配置设置显式 HTTP User-Agent。
func WithUserAgent(userAgent string) Option {
	return func(o *clientOptions) {
		o.userAgent = strings.TrimSpace(userAgent)
	}
}

// WithRESTConfig 显式指定基础 *rest.Config（内部自动拷贝后再应用选项），不再读取 kubeconfig 文件或集群内凭据。
func WithRESTConfig(cfg *rest.Config) Option {
	return func(o *clientOptions) {
		o.restConfig = cfg
	}
}

func resolveClientOptions(opts []Option) clientOptions {
	o := clientOptions{
		qps:   DefaultQPS,
		burst: DefaultBurst,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

func applyClientOptions(cfg *rest.Config, o clientOptions) *rest.Config {
	copied := rest.CopyConfig(cfg)
	if o.qps > 0 {
		copied.QPS = o.qps
	}
	if o.burst > 0 {
		copied.Burst = o.burst
	}
	if o.userAgent != "" {
		copied.UserAgent = o.userAgent
	}
	return copied
}

// NewRESTConfig 根据配置构造 Kubernetes *rest.Config：
// 显式通过 WithRESTConfig 注入时优先采用；否则显式指定 kubeconfig 时直接加载该文件，
// 留空时优先尝试 InClusterConfig，失败后回退至 KUBECONFIG 环境变量或默认路径。
func NewRESTConfig(cfg *k8sv1.Kubernetes, opts ...Option) (*rest.Config, error) {
	o := resolveClientOptions(opts)
	var normalized *k8sv1.Kubernetes
	if cfg != nil {
		normalized = proto.Clone(cfg).(*k8sv1.Kubernetes)
		if err := normalized.Apply(); err != nil {
			return nil, fmt.Errorf("k8s: config: %w", err)
		}
	}
	if o.restConfig != nil {
		return applyClientOptions(o.restConfig, o), nil
	}
	if normalized != nil {
		if explicit := strings.TrimSpace(normalized.GetKubeconfig()); explicit != "" {
			restCfg, err := clientcmd.BuildConfigFromFlags("", explicit)
			if err != nil {
				return nil, fmt.Errorf("k8s: load kubeconfig %q: %w", explicit, err)
			}
			return applyClientOptions(restCfg, o), nil
		}
	}

	if restCfg, err := rest.InClusterConfig(); err == nil {
		return applyClientOptions(restCfg, o), nil
	}

	kubeconfigPath := strings.TrimSpace(os.Getenv("KUBECONFIG"))
	if kubeconfigPath == "" {
		kubeconfigPath = clientcmd.RecommendedHomeFile
	}
	restCfg, err := clientcmd.BuildConfigFromFlags("", kubeconfigPath)
	if err != nil {
		return nil, fmt.Errorf("k8s: build config: %w", err)
	}
	return applyClientOptions(restCfg, o), nil
}

// RESTConfigFromKubeconfig 将原始 kubeconfig YAML 字节解析为 *rest.Config 并应用客户端选项。
func RESTConfigFromKubeconfig(raw []byte, opts ...Option) (*rest.Config, error) {
	if len(raw) == 0 {
		return nil, errors.New("k8s: kubeconfig data is empty")
	}
	rc, err := clientcmd.RESTConfigFromKubeConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("k8s: parse kubeconfig: %w", err)
	}
	return applyClientOptions(rc, resolveClientOptions(opts)), nil
}

// NewClientset 根据配置构造必选 Kubernetes *kubernetes.Clientset。
func NewClientset(cfg *k8sv1.Kubernetes, opts ...Option) (*kubernetes.Clientset, error) {
	restCfg, err := NewRESTConfig(cfg, opts...)
	if err != nil {
		return nil, err
	}
	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("k8s: create clientset: %w", err)
	}
	return cs, nil
}

// NewOptional 根据配置构造可选 Kubernetes 客户端：cfg 为 nil 时返回 (nil, nil)。
func NewOptional(cfg *k8sv1.Kubernetes, opts ...Option) (kubernetes.Interface, error) {
	if cfg == nil {
		return nil, nil
	}
	return NewClientset(cfg, opts...)
}

// ResolveNamespace 优先返回配置中显式指定的 namespace，留空时回退至 GetCurrentNamespace。
func ResolveNamespace(cfg *k8sv1.Kubernetes) string {
	if ns := strings.TrimSpace(cfg.GetNamespace()); ns != "" {
		return ns
	}
	return GetCurrentNamespace()
}

// GetCurrentNamespace 获取当前 Pod 所在的命名空间（依次读取 ServiceAccount 文件、POD_NAMESPACE 环境变量，最后回退至 default）。
func GetCurrentNamespace() string {
	if ns, err := os.ReadFile(serviceAccountNamespaceFile); err == nil {
		if trimmed := strings.TrimSpace(string(ns)); trimmed != "" {
			return trimmed
		}
	}
	if ns := strings.TrimSpace(os.Getenv("POD_NAMESPACE")); ns != "" {
		return ns
	}
	return "default"
}

// GetPodName 获取当前 Pod 名称（优先读取 HOSTNAME 环境变量，回退至 os.Hostname）。
func GetPodName() string {
	if name := strings.TrimSpace(os.Getenv("HOSTNAME")); name != "" {
		return name
	}
	hostname, _ := os.Hostname()
	return hostname
}

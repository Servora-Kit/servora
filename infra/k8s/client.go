// Package k8s 提供 Kubernetes REST 配置、Clientset 与 Pod 运行环境检测封装。
package k8s

import (
	"fmt"
	"os"
	"strings"

	k8sv1 "github.com/Servora-Kit/servora/api/go/servora/infra/k8s/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const serviceAccountNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// NewRESTConfig 根据配置构造 Kubernetes *rest.Config：
// 显式指定 kubeconfig 时直接加载该文件；否则优先尝试 InClusterConfig，失败后回退至 KUBECONFIG 环境变量或默认路径。
func NewRESTConfig(cfg *k8sv1.Kubernetes) (*rest.Config, error) {
	if cfg != nil {
		if err := cfg.Apply(); err != nil {
			return nil, fmt.Errorf("k8s: config: %w", err)
		}
		if explicit := strings.TrimSpace(cfg.GetKubeconfig()); explicit != "" {
			restCfg, err := clientcmd.BuildConfigFromFlags("", explicit)
			if err != nil {
				return nil, fmt.Errorf("k8s: load kubeconfig %q: %w", explicit, err)
			}
			return restCfg, nil
		}
	}

	if restCfg, err := rest.InClusterConfig(); err == nil {
		return restCfg, nil
	}

	kubeconfigPath := strings.TrimSpace(os.Getenv("KUBECONFIG"))
	if kubeconfigPath == "" {
		kubeconfigPath = clientcmd.RecommendedHomeFile
	}
	restCfg, err := clientcmd.BuildConfigFromFlags("", kubeconfigPath)
	if err != nil {
		return nil, fmt.Errorf("k8s: build config: %w", err)
	}
	return restCfg, nil
}

// NewClientset 根据配置构造 Kubernetes *kubernetes.Clientset。
func NewClientset(cfg *k8sv1.Kubernetes) (*kubernetes.Clientset, error) {
	restCfg, err := NewRESTConfig(cfg)
	if err != nil {
		return nil, err
	}
	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("k8s: create clientset: %w", err)
	}
	return cs, nil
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

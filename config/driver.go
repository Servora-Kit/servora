// Package config 提供与 DI 框架无关的两阶段配置加载、正交配置段扫描及按需远端配置源注入能力。
package config

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	kconfig "github.com/go-kratos/kratos/v3/config"
)

// SourceDriver 描述一个显式按需注入的远端配置中心驱动（无全局可变注册表）。
type SourceDriver struct {
	// Name 对应 YAML 顶层 source.<Name> 子键（如 "etcd"、"consul"、"nacos"）。
	Name string
	// Build 解码并校验 source.<Name> 配置段；当驱动配置为未启用（如 enable: false）时返回 (nil, nil)。
	Build func(val kconfig.Value) (kconfig.Source, error)
}

// Option 配置 Load 的加载行为。
type Option func(*options)

type options struct {
	envPrefix     string
	remoteDrivers []SourceDriver
	extraSources  []kconfig.Source
}

// WithEnvPrefix 指定环境变量覆盖源的前缀（如 "IDENTITY_"）；为空时读取全部无前缀环境变量。
func WithEnvPrefix(prefix string) Option {
	return func(o *options) {
		o.envPrefix = prefix
	}
}

// WithRemoteSource 显式注入一个或多个按需激活的远端配置中心驱动。
func WithRemoteSource(drivers ...SourceDriver) Option {
	return func(o *options) {
		o.remoteDrivers = append(o.remoteDrivers, drivers...)
	}
}

// WithSources 追加额外的 Kratos 配置源（优先级位于远端配置中心之后、环境变量之前）。
func WithSources(extra ...kconfig.Source) Option {
	return func(o *options) {
		for _, src := range extra {
			if src != nil {
				o.extraSources = append(o.extraSources, src)
			}
		}
	}
}

// SelectDriver 检查顶层 section（如 "source" 或 "registry"）下是否声明了单一驱动子键：
//   - 未声明该段、值为 nil 或空映射时返回 ("", nil, false, nil)；
//   - 声明了非映射类型时返回类型错误；
//   - 同时声明了多个驱动子键时拒绝歧义并返回排序后的冲突键名；
//   - 仅声明一个子键时返回 (name, cfg.Value(section+"."+name), true, nil)。
func SelectDriver(cfg kconfig.Config, section string) (string, kconfig.Value, bool, error) {
	raw := cfg.Value(section)
	entries, err := raw.Map()
	if err != nil {
		if errors.Is(err, kconfig.ErrNotFound) || raw.Load() == nil {
			return "", nil, false, nil
		}
		return "", nil, false, fmt.Errorf("%s section must be a map: %w", section, err)
	}
	if len(entries) == 0 {
		return "", nil, false, nil
	}
	keys := slices.Sorted(maps.Keys(entries))
	if len(keys) > 1 {
		return "", nil, false, fmt.Errorf("%s: multiple drivers configured (%s), want at most one", section, strings.Join(keys, ", "))
	}
	name := keys[0]
	return name, cfg.Value(section + "." + name), true, nil
}

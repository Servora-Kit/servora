package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	kconfig "github.com/go-kratos/kratos/v3/config"
	"github.com/go-kratos/kratos/v3/config/env"
	"github.com/go-kratos/kratos/v3/config/file"
)

// Load 执行两阶段配置加载：
//  1. 预加载本地文件/目录源与环境变量源（确保 source 段内的 ${ENV:default} 占位符同样生效）；
//  2. 检查顶层 "source" 段并匹配显式传入的 SourceDriver（配置了但未传驱动或配置了多驱动时立即报错）；
//  3. 按 [本地文件源..., remoteSource(若有), extraSources..., env.NewSource(envPrefix)] 构造最终配置并加载；
//  4. 返回幂等 Close 包装实例（先停 Kratos watcher，再关闭实现 Close() error 的远端配置源）。
func Load(configPath string, opts ...Option) (kconfig.Config, error) {
	var o options
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}

	driverMap, err := indexRemoteDrivers(o.remoteDrivers)
	if err != nil {
		return nil, err
	}

	initialFiles, err := buildFileSources(configPath)
	if err != nil {
		return nil, err
	}

	preSources := make([]kconfig.Source, 0, len(initialFiles)+1)
	preSources = append(preSources, initialFiles...)
	preSources = append(preSources, env.NewSource(o.envPrefix))

	tempCfg := kconfig.New(
		kconfig.WithSource(preSources...),
		kconfig.WithResolveActualTypes(true),
	)
	if err := tempCfg.Load(); err != nil {
		_ = tempCfg.Close()
		return nil, err
	}

	remoteSource, err := resolveRemoteSource(tempCfg, driverMap)
	_ = tempCfg.Close()
	if err != nil {
		return nil, err
	}

	finalFiles, err := buildFileSources(configPath)
	if err != nil {
		_ = closeSource(remoteSource)
		return nil, err
	}

	finalSources := make([]kconfig.Source, 0, len(finalFiles)+len(o.extraSources)+2)
	finalSources = append(finalSources, finalFiles...)
	if remoteSource != nil {
		finalSources = append(finalSources, remoteSource)
	}
	finalSources = append(finalSources, o.extraSources...)
	finalSources = append(finalSources, env.NewSource(o.envPrefix))

	c := &loadedConfig{
		Config: kconfig.New(
			kconfig.WithSource(finalSources...),
			kconfig.WithResolveActualTypes(true),
		),
		source: remoteSource,
	}
	if err := c.Load(); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func indexRemoteDrivers(drivers []SourceDriver) (map[string]SourceDriver, error) {
	if len(drivers) == 0 {
		return nil, nil
	}
	out := make(map[string]SourceDriver, len(drivers))
	for i, d := range drivers {
		name := strings.TrimSpace(d.Name)
		if name == "" {
			return nil, fmt.Errorf("config: remote source driver[%d]: empty name", i)
		}
		if d.Build == nil {
			return nil, fmt.Errorf("config: remote source driver %q: nil Build", name)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("config: duplicate remote source driver %q", name)
		}
		d.Name = name
		out[name] = d
	}
	return out, nil
}

func resolveRemoteSource(cfg kconfig.Config, drivers map[string]SourceDriver) (kconfig.Source, error) {
	name, val, ok, err := SelectDriver(cfg, "source")
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if !ok {
		return nil, nil
	}
	drv, registered := drivers[name]
	if !registered {
		available := slices.Sorted(maps.Keys(drivers))
		if len(available) == 0 {
			return nil, fmt.Errorf("config: source.%s is configured, but no SourceDriver was registered (pass config.WithRemoteSource or bootstrap.WithConfigSource)", name)
		}
		return nil, fmt.Errorf("config: source.%s is configured, but driver %q was not registered (registered: %s)", name, name, strings.Join(available, ", "))
	}
	src, err := drv.Build(val)
	if err != nil {
		return nil, fmt.Errorf("config: source.%s: %w", name, err)
	}
	return src, nil
}

type loadedConfig struct {
	kconfig.Config
	source    kconfig.Source
	closeOnce sync.Once
	closeErr  error
}

func (c *loadedConfig) Close() error {
	c.closeOnce.Do(func() {
		c.closeErr = errors.Join(c.Config.Close(), closeSource(c.source))
	})
	return c.closeErr
}

func closeSource(source kconfig.Source) error {
	if closer, ok := source.(interface{ Close() error }); ok {
		return closer.Close()
	}
	return nil
}

// buildFileSources 将单文件或目录路径转换为 Kratos 可加载的文件配置源列表。
// 预先展开目录为多个文件源，既保留多文件合并语义，又避免运行期 watch 目录触发 "is a directory" 错误。
func buildFileSources(configPath string) ([]kconfig.Source, error) {
	info, err := os.Stat(configPath)
	if err != nil {
		return nil, fmt.Errorf("stat config path: %w", err)
	}
	if !info.IsDir() {
		return []kconfig.Source{file.NewSource(configPath)}, nil
	}

	entries, err := os.ReadDir(configPath)
	if err != nil {
		return nil, fmt.Errorf("read config dir: %w", err)
	}

	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		paths = append(paths, filepath.Join(configPath, entry.Name()))
	}

	slices.Sort(paths)
	if len(paths) == 0 {
		return nil, fmt.Errorf("config dir %q contains no files", configPath)
	}

	sources := make([]kconfig.Source, 0, len(paths))
	for _, path := range paths {
		sources = append(sources, file.NewSource(path))
	}
	return sources, nil
}

// Package bootstrap 提供 100% DI 框架中立的服务启动运行时、显式驱动注入与 LIFO 资源生命周期管理。
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	bootstrapv1 "github.com/Servora-Kit/servora/api/go/servora/bootstrap/v1"
	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	"github.com/Servora-Kit/servora/config"
	slogger "github.com/Servora-Kit/servora/obs/logger"
	"github.com/Servora-Kit/servora/obs/metrics"
	"github.com/Servora-Kit/servora/obs/tracing"

	"github.com/go-kratos/kratos/v3"
	kconfig "github.com/go-kratos/kratos/v3/config"
	klog "github.com/go-kratos/kratos/v3/log"
	kregistry "github.com/go-kratos/kratos/v3/registry"
)

// RegistryContext 向服务注册与发现驱动提供已解析的应用身份与主机信息。
type RegistryContext struct {
	AppName  string
	Hostname string
	Logger   *slog.Logger
}

// RegistryInstance 承载激活后的服务注册与发现实例、可选 ServiceID 覆盖策略与关闭钩子。
type RegistryInstance struct {
	Registrar kregistry.Registrar
	Discovery kregistry.Discovery
	// ServiceID 非空时覆盖默认的 "<app.name>-<hostname>"（例如 Kubernetes Pod 直接使用 hostname）。
	ServiceID string
	// Close 非空时纳入 Runtime.Close LIFO 首位释放。
	Close func(context.Context) error
}

// RegistryDriver 描述一个按需显式注入的服务注册与发现驱动（无全局可变注册表）。
type RegistryDriver struct {
	// Name 对应 YAML 顶层 registry.<Name> 子键（如 "k8s"、"etcd"、"consul"、"nacos"）。
	Name string
	// Build 解码并构造注册/发现实例；当配置显式关闭（如 enable: false）时返回 (nil, nil)。
	Build func(ctx RegistryContext, val kconfig.Value) (*RegistryInstance, error)
}

// Runtime 扁平化导出启动期核心产物并托管 runtime 自有资源的 LIFO 关闭顺序。
type Runtime struct {
	App       *bootstrapv1.App
	Obs       *obsv1.Observability
	Config    kconfig.Config
	Logger    *slog.Logger
	Metrics   *metrics.Metrics
	Registrar kregistry.Registrar
	Discovery kregistry.Discovery

	serviceID string
	closeOnce sync.Once
	closeErr  error
	cleanups  []func(context.Context) error
}

// Option 配置 NewRuntime 的启动行为。
type Option func(*options)

type options struct {
	name            string
	version         string
	envPrefix       bool
	logHandlerFunc  slogger.LogHandlerFunc
	configDrivers   []config.SourceDriver
	registryDrivers []RegistryDriver
}

// Name 设置配置加载前的应用服务名默认值。
func Name(name string) Option {
	return func(o *options) { o.name = name }
}

// Version 设置配置加载前的应用版本默认值。
func Version(version string) Option {
	return func(o *options) { o.version = version }
}

// WithEnvPrefix 启用基于 Name 选项派生的环境变量前缀（如 identity.service -> IDENTITY_）。
func WithEnvPrefix() Option {
	return func(o *options) { o.envPrefix = true }
}

// WithLogHandlerFunc 自定义本地 stdout/file 日志后端的 slog.Handler 工厂。
func WithLogHandlerFunc(f slogger.LogHandlerFunc) Option {
	return func(o *options) { o.logHandlerFunc = f }
}

// WithConfigSource 显式注入一个或多个远端配置中心驱动。
func WithConfigSource(drivers ...config.SourceDriver) Option {
	return func(o *options) {
		o.configDrivers = append(o.configDrivers, drivers...)
	}
}

// WithRegistry 显式注入一个或多个服务注册与发现驱动。
func WithRegistry(drivers ...RegistryDriver) Option {
	return func(o *options) {
		o.registryDrivers = append(o.registryDrivers, drivers...)
	}
}

var hostnameFn = os.Hostname

// NewRuntime 加载配置并按顺序初始化日志、链路追踪、指标与可选服务注册发现。
// 任一步骤失败均逆序回滚已创建的资源。
func NewRuntime(configPath string, opts ...Option) (*Runtime, error) {
	var o options
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	if o.envPrefix && o.name == "" {
		return nil, errors.New("bootstrap: WithEnvPrefix requires Name option")
	}

	regDrivers, err := indexRegistryDrivers(o.registryDrivers)
	if err != nil {
		return nil, err
	}

	var cfgOpts []config.Option
	if o.envPrefix {
		prefix := strings.ToUpper(strings.TrimSuffix(o.name, ".service")) + "_"
		cfgOpts = append(cfgOpts, config.WithEnvPrefix(prefix))
	}
	if len(o.configDrivers) > 0 {
		cfgOpts = append(cfgOpts, config.WithRemoteSource(o.configDrivers...))
	}

	cfg, err := config.Load(configPath, cfgOpts...)
	if err != nil {
		return nil, err
	}

	app := &bootstrapv1.App{}
	obs := &obsv1.Observability{}
	if err := config.Scan(cfg, app, obs); err != nil {
		_ = cfg.Close()
		return nil, err
	}

	if err := resolveAppIdentity(app, o.name, o.version); err != nil {
		_ = cfg.Close()
		return nil, err
	}

	hostname, err := hostnameFn()
	if err != nil {
		_ = cfg.Close()
		return nil, fmt.Errorf("bootstrap: hostname: %w", err)
	}
	serviceID := fmt.Sprintf("%s-%s", app.Name, hostname)

	sl, logCloser, err := slogger.New(obs, app, slogger.WithLogHandlerFunc(o.logHandlerFunc))
	if err != nil {
		_ = cfg.Close()
		return nil, fmt.Errorf("bootstrap: logger: %w", err)
	}
	appLogger := sl.With("service", app.Name)
	klog.SetDefault(appLogger)

	traceCloser, err := tracing.New(obs, app)
	if err != nil {
		_ = logCloser(context.Background())
		_ = cfg.Close()
		return nil, fmt.Errorf("bootstrap: tracing: %w", err)
	}

	m, metricsCloser, err := metrics.New(obs, app)
	if err != nil {
		_ = traceCloser(context.Background())
		_ = logCloser(context.Background())
		_ = cfg.Close()
		return nil, fmt.Errorf("bootstrap: metrics: %w", err)
	}

	cleanups := []func(context.Context) error{
		func(context.Context) error { return cfg.Close() },
		logCloser,
		traceCloser,
		metricsCloser,
	}

	regInst, err := resolveRegistry(cfg, RegistryContext{
		AppName:  app.Name,
		Hostname: hostname,
		Logger:   appLogger,
	}, regDrivers)
	if err != nil {
		for _, fn := range slices.Backward(cleanups) {
			_ = runCleanup(context.Background(), fn)
		}
		return nil, err
	}

	var (
		registrar kregistry.Registrar
		discovery kregistry.Discovery
	)
	if regInst != nil {
		registrar = regInst.Registrar
		discovery = regInst.Discovery
		if regInst.ServiceID != "" {
			serviceID = regInst.ServiceID
		}
		if regInst.Close != nil {
			cleanups = append(cleanups, regInst.Close)
		}
	}

	return &Runtime{
		App:       app,
		Obs:       obs,
		Config:    cfg,
		Logger:    appLogger,
		Metrics:   m,
		Registrar: registrar,
		Discovery: discovery,
		serviceID: serviceID,
		cleanups:  cleanups,
	}, nil
}

// Scan 校验 Runtime 与其 Config 后委托 config.Scan 解码并校验目标配置段。
func Scan(rt *Runtime, targets ...any) error {
	if rt == nil {
		return errors.New("bootstrap: scan: nil runtime")
	}
	if rt.Config == nil {
		return errors.New("bootstrap: scan: nil config")
	}
	return config.Scan(rt.Config, targets...)
}

// NewApp 使用 Runtime 的 ID、Name、Version、Metadata（及非空的 Registrar）构造 Kratos 应用；
// 调用方可通过 opts 追加传输层 Server、生命周期钩子或覆盖默认属性。
func (r *Runtime) NewApp(opts ...kratos.Option) *kratos.App {
	appOpts := make([]kratos.Option, 0, 5+len(opts))
	appOpts = append(appOpts,
		kratos.ID(r.serviceID),
		kratos.Name(r.App.GetName()),
		kratos.Version(r.App.GetVersion()),
		kratos.Metadata(r.App.GetMetadata()),
	)
	if r.Registrar != nil {
		appOpts = append(appOpts, kratos.Registrar(r.Registrar))
	}
	appOpts = append(appOpts, opts...)
	return kratos.New(appOpts...)
}

// Run 构建并运行 Kratos 应用，保证业务 cleanup 先于 Runtime 资源关闭。
func (r *Runtime) Run(build func() (*kratos.App, func(), error)) (err error) {
	defer func() {
		err = errors.Join(err, r.Close(context.Background()))
	}()

	app, cleanup, err := build()
	if err != nil {
		return err
	}
	if cleanup != nil {
		defer cleanup()
	}
	return app.Run()
}

// Close 按严格 LIFO 顺序（registry -> metrics -> tracing -> logger -> config）幂等释放 Runtime 自有资源。
func (r *Runtime) Close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		var joined error
		for i, v := range slices.Backward(r.cleanups) {
			joined = errors.Join(joined, runCleanup(ctx, v))
			if i > 0 {
				if err := ctx.Err(); err != nil {
					joined = errors.Join(joined, err)
					break
				}
			}
		}
		r.closeErr = joined
	})
	return r.closeErr
}

func runCleanup(ctx context.Context, cleanup func(context.Context) error) (err error) {
	if cleanup == nil {
		return nil
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			err = errors.Join(err, fmt.Errorf("panic: %v", recovered))
		}
	}()
	return cleanup(ctx)
}

func indexRegistryDrivers(drivers []RegistryDriver) (map[string]RegistryDriver, error) {
	if len(drivers) == 0 {
		return nil, nil
	}
	out := make(map[string]RegistryDriver, len(drivers))
	for i, d := range drivers {
		name := strings.TrimSpace(d.Name)
		if name == "" {
			return nil, fmt.Errorf("bootstrap: registry driver[%d]: empty name", i)
		}
		if d.Build == nil {
			return nil, fmt.Errorf("bootstrap: registry driver %q: nil Build", name)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("bootstrap: duplicate registry driver %q", name)
		}
		d.Name = name
		out[name] = d
	}
	return out, nil
}

func resolveRegistry(cfg kconfig.Config, regCtx RegistryContext, drivers map[string]RegistryDriver) (*RegistryInstance, error) {
	name, val, ok, err := config.SelectDriver(cfg, "registry")
	if err != nil {
		return nil, fmt.Errorf("bootstrap: %w", err)
	}
	if !ok {
		return nil, nil
	}
	drv, registered := drivers[name]
	if !registered {
		available := slices.Sorted(maps.Keys(drivers))
		if len(available) == 0 {
			return nil, fmt.Errorf("bootstrap: registry.%s is configured, but no RegistryDriver was registered (pass bootstrap.WithRegistry)", name)
		}
		return nil, fmt.Errorf("bootstrap: registry.%s is configured, but driver %q was not registered (registered: %s)", name, name, strings.Join(available, ", "))
	}
	inst, err := drv.Build(regCtx, val)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: registry.%s: %w", name, err)
	}
	return inst, nil
}

func resolveAppIdentity(app *bootstrapv1.App, defaultName, defaultVersion string) error {
	if app.Name == "" {
		app.Name = defaultName
	}
	if app.Version == "" {
		app.Version = defaultVersion
	}
	if app.Name == "" {
		return errors.New("bootstrap: app name is required")
	}
	if app.Version == "" {
		return errors.New("bootstrap: app version is required")
	}
	if app.Metadata == nil {
		app.Metadata = make(map[string]string)
	}
	return nil
}

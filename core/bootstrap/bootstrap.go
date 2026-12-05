package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"

	corev1 "github.com/Servora-Kit/servora/api/gen/go/servora/core/v1"
	"github.com/Servora-Kit/servora/core/bootstrap/config"
	slogger "github.com/Servora-Kit/servora/obs/logger"
	"github.com/Servora-Kit/servora/obs/metrics"
	"github.com/Servora-Kit/servora/obs/tracing"

	"github.com/go-kratos/kratos/v3"
	kconfig "github.com/go-kratos/kratos/v3/config"
	klog "github.com/go-kratos/kratos/v3/log"
)

// Runtime 聚合启动阶段产物与 runtime 级资源清理句柄，仅作为启动装配根使用；
// 业务依赖通过 ProviderSet 展开的细粒度字段注入。
type Runtime struct {
	Bootstrap *corev1.Bootstrap
	Config    kconfig.Config
	Logger    *slog.Logger
	Metrics   *metrics.Metrics

	serviceID string

	closeOnce sync.Once
	closeErr  error
	cleanups  []func(context.Context) error
}

// Option 配置 Runtime 创建行为。
type Option func(*options)

type options struct {
	name           string
	version        string
	envPrefix      bool
	logHandlerFunc slogger.LogHandlerFunc
}

// Name 设置配置加载前的服务名默认值。
func Name(name string) Option {
	return func(o *options) { o.name = name }
}

// Version 设置配置加载前的服务版本默认值。
func Version(version string) Option {
	return func(o *options) { o.version = version }
}

// WithEnvPrefix 启用基于 Name option 的环境变量前缀。
func WithEnvPrefix() Option {
	return func(o *options) { o.envPrefix = true }
}

// WithLogHandlerFunc overrides stdout/file slog handler creation for runtime logging.
func WithLogHandlerFunc(f slogger.LogHandlerFunc) Option {
	return func(o *options) { o.logHandlerFunc = f }
}

var hostnameFn = os.Hostname

// NewRuntime 加载配置并初始化日志、追踪、指标与 Kratos 应用默认项。
func NewRuntime(configPath string, opts ...Option) (*Runtime, error) {
	var o options
	for _, fn := range opts {
		fn(&o)
	}
	if o.envPrefix && o.name == "" {
		return nil, errors.New("bootstrap: WithEnvPrefix requires Name option")
	}

	bc, c, err := config.LoadBootstrap(configPath, o.name, o.envPrefix)
	if err != nil {
		return nil, err
	}

	if bc.App == nil {
		bc.App = &corev1.App{}
	}
	if err := resolveAppIdentity(bc.App, o.name, o.version); err != nil {
		_ = c.Close()
		return nil, err
	}

	hostname, err := hostnameFn()
	if err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("bootstrap: hostname: %w", err)
	}
	serviceID := fmt.Sprintf("%s-%s", bc.App.Name, hostname)
	if bc.GetRegistry().GetKubernetes().GetEnable() {
		serviceID = hostname
	}

	sl, logCloser, err := slogger.New(bc, slogger.WithLogHandlerFunc(o.logHandlerFunc))
	if err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("bootstrap: logger: %w", err)
	}
	appLogger := sl.With("service", bc.App.Name)
	klog.SetDefault(appLogger)

	traceCloser, err := tracing.New(bc.GetObs(), bc.App)
	if err != nil {
		_ = logCloser(context.Background())
		_ = c.Close()
		return nil, fmt.Errorf("bootstrap: tracing: %w", err)
	}

	m, metricsCloser, err := metrics.New(bc.GetObs(), bc.App)
	if err != nil {
		_ = traceCloser(context.Background())
		_ = logCloser(context.Background())
		_ = c.Close()
		return nil, fmt.Errorf("bootstrap: metrics: %w", err)
	}

	return &Runtime{
		Bootstrap: bc,
		Config:    c,
		Logger:    appLogger,
		Metrics:   m,
		serviceID: serviceID,
		cleanups: []func(context.Context) error{
			func(context.Context) error { return c.Close() },
			logCloser,
			traceCloser,
			metricsCloser,
		},
	}, nil
}

// NewApp 使用 Runtime 的 ID、Name、Version、Metadata 构造 Kratos 应用；
// 日志已由 NewRuntime 绑定为 Kratos 默认 logger，server、registrar 与 lifecycle hooks 通过 opts 传入。
func (r *Runtime) NewApp(opts ...kratos.Option) *kratos.App {
	appOpts := []kratos.Option{
		kratos.ID(r.serviceID),
		kratos.Name(r.Bootstrap.App.Name),
		kratos.Version(r.Bootstrap.App.Version),
		kratos.Metadata(r.Bootstrap.App.Metadata),
	}
	appOpts = append(appOpts, opts...)
	return kratos.New(appOpts...)
}

// Run 构建并运行 Kratos 应用，确保业务 cleanup 先于 Runtime 资源关闭。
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

// Close 按 LIFO 顺序仅释放 Runtime 自有资源；重复调用返回第一次关闭得到的同一个错误。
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

func resolveAppIdentity(app *corev1.App, defaultName, defaultVersion string) error {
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

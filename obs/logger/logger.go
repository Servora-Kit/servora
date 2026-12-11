package logger

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/term"

	bootstrapv1 "github.com/Servora-Kit/servora/api/go/servora/bootstrap/v1"
	obsv1 "github.com/Servora-Kit/servora/api/go/servora/obs/v1"
	"github.com/Servora-Kit/servora/obs/internal/otelutil"
)

// LogHandlerFunc is a factory that produces an slog.Handler writing to w.
// Servora calls it once per local backend (stdout / file), providing the
// appropriate io.Writer. OTel backend is independent and unaffected.
type LogHandlerFunc func(w io.Writer, level slog.Level) slog.Handler

// Option configures logger.New.
type Option func(*options)

type options struct {
	handlerFunc LogHandlerFunc
}

// WithLogHandlerFunc replaces the default zerolog encoding engine for
// stdout and file backends. The factory is called with the io.Writer
// that servora manages (os.Stdout or lumberjack). OTel is unaffected.
func WithLogHandlerFunc(f LogHandlerFunc) Option {
	return func(o *options) { o.handlerFunc = f }
}

// isTerminal is injectable for testing.
var isTerminal = func(fd uintptr) bool {
	return term.IsTerminal(int(fd))
}

// New 从 Observability 与 App 配置组装日志器，并在创建任何 backend 前校验全部配置。
// 未启用可释放资源时 closer 仍可调用；调用方必须在关闭时执行 closer。
// 配置无效时返回错误，且不创建任何 backend。
func New(obs *obsv1.Observability, app *bootstrapv1.App, opts ...Option) (*slog.Logger, func(context.Context) error, error) {
	if obs != nil {
		if err := obs.Apply(); err != nil {
			return nil, nil, err
		}
	}
	if app != nil {
		if err := app.Apply(); err != nil {
			return nil, nil, err
		}
	}
	var o options
	for _, fn := range opts {
		fn(&o)
	}

	env := envOf(app)
	lc := logCfgOf(obs)
	lvl := levelOf(lc)
	backends := lc.GetBackends()

	// Pre-validate all OTel backends before opening any local/remote resources.
	otelTransports := make(map[int]otelutil.Transport)
	for i, b := range backends {
		x, ok := b.GetBackend().(*obsv1.Log_LogBackend_Otel)
		if !ok || x.Otel == nil {
			continue
		}
		merged := otelutil.MergeOtlp(obs.GetOtlp(), x.Otel.GetOtlp())
		transport, err := otelutil.ResolveTransport(merged)
		if err != nil {
			return nil, nil, fmt.Errorf("logger: backends[%d].otel: %w", i, err)
		}
		otelTransports[i] = transport
	}

	var (
		handlers []slog.Handler
		closers  []func(context.Context) error
	)

	for i, b := range backends {
		switch x := b.GetBackend().(type) {
		case *obsv1.Log_LogBackend_Stdout:
			handlers = append(handlers, wrapTraceContext(buildStdoutHandler(o.handlerFunc, x.Stdout, env, lvl)))
		case *obsv1.Log_LogBackend_File:
			h, closer := buildFileHandler(o.handlerFunc, x.File, lvl)
			if h != nil {
				handlers = append(handlers, wrapTraceContext(h))
				if closer != nil {
					closers = append(closers, closer)
				}
			}
		case *obsv1.Log_LogBackend_Otel:
			transport, ok := otelTransports[i]
			if !ok {
				continue
			}
			h, closer, err := buildOtelHandler(transport, app, lvl)
			if err != nil {
				_ = closeAll(context.Background(), closers)
				return nil, nil, fmt.Errorf("logger: backends[%d].otel: %w", i, err)
			}
			handlers = append(handlers, h)
			closers = append(closers, closer)
		case *obsv1.Log_LogBackend_Noop:
			handlers = append(handlers, slog.DiscardHandler)
		}
	}

	if len(handlers) == 0 {
		handlers = append(handlers, wrapTraceContext(buildStdoutHandler(o.handlerFunc, nil, env, lvl)))
	}

	closer := func(ctx context.Context) error {
		return closeAll(ctx, closers)
	}

	return slog.New(fanout(handlers)), closer, nil
}

func closeAll(ctx context.Context, closers []func(context.Context) error) error {
	var joined error
	for _, c := range closers {
		joined = errors.Join(joined, c(ctx))
	}
	return joined
}

// --- stdout backend ---

func buildStdoutHandler(userFactory LogHandlerFunc, cfg *obsv1.Log_StdoutBackend, env string, lvl slog.Level) slog.Handler {
	if userFactory != nil {
		return userFactory(os.Stdout, lvl)
	}
	return defaultStdoutHandler(cfg, env, lvl)
}

func defaultStdoutHandler(cfg *obsv1.Log_StdoutBackend, env string, lvl slog.Level) slog.Handler {
	wantJSON := resolveStdoutJSON(cfg, env)
	if wantJSON {
		zl := zerolog.New(os.Stdout).Level(zerologLevel(lvl)).With().Timestamp().Logger()
		return zerolog.NewSlogHandler(zl)
	}
	useColor := isTerminal(os.Stdout.Fd())
	cw := zerolog.ConsoleWriter{Out: os.Stdout, NoColor: !useColor, TimeFormat: time.TimeOnly}
	zl := zerolog.New(cw).Level(zerologLevel(lvl)).With().Timestamp().Logger()
	return zerolog.NewSlogHandler(zl)
}

func resolveStdoutJSON(cfg *obsv1.Log_StdoutBackend, env string) bool {
	if cfg != nil {
		switch cfg.GetFormat() {
		case obsv1.Log_LOG_FORMAT_JSON:
			return true
		case obsv1.Log_LOG_FORMAT_TEXT:
			return false
		}
	}
	return env != "dev" && env != ""
}

// --- helpers ---

func envOf(app *bootstrapv1.App) string {
	if app.GetEnv() == "" {
		return "dev"
	}
	return app.GetEnv()
}

func logCfgOf(obs *obsv1.Observability) *obsv1.Log {
	if obs.GetLog() == nil {
		return &obsv1.Log{}
	}
	return obs.GetLog()
}

func levelOf(lc *obsv1.Log) slog.Level {
	switch lc.GetLevel() {
	case obsv1.Log_LOG_LEVEL_DEBUG:
		return slog.LevelDebug
	case obsv1.Log_LOG_LEVEL_WARN:
		return slog.LevelWarn
	case obsv1.Log_LOG_LEVEL_ERROR:
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func zerologLevel(lvl slog.Level) zerolog.Level {
	switch {
	case lvl <= slog.LevelDebug:
		return zerolog.DebugLevel
	case lvl <= slog.LevelInfo:
		return zerolog.InfoLevel
	case lvl <= slog.LevelWarn:
		return zerolog.WarnLevel
	default:
		return zerolog.ErrorLevel
	}
}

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

	corev1 "github.com/Servora-Kit/servora/api/gen/go/servora/core/v1"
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

// New 从 Bootstrap 配置组装日志器，并在创建任何 backend 前校验全部配置。
// 未启用可释放资源时 closer 仍可调用；调用方必须在关闭时执行 closer。
// 配置无效时返回错误，且不创建任何 backend。
func New(bc *corev1.Bootstrap, opts ...Option) (*slog.Logger, func(context.Context) error, error) {
	if bc != nil {
		if err := bc.Apply(); err != nil {
			return nil, nil, err
		}
	}
	var o options
	for _, fn := range opts {
		fn(&o)
	}

	env := envOf(bc)
	lc := logCfgOf(bc)
	lvl := levelOf(lc)
	backends := lc.GetBackends()

	// Pre-validate all OTel backends before opening any local/remote resources.
	otelTransports := make(map[int]otelutil.Transport)
	for i, b := range backends {
		x, ok := b.GetBackend().(*corev1.Log_LogBackend_Otel)
		if !ok || x.Otel == nil {
			continue
		}
		merged := otelutil.MergeOtlp(bc.GetObs().GetOtlp(), x.Otel.GetOtlp())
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
		case *corev1.Log_LogBackend_Stdout:
			handlers = append(handlers, wrapTraceContext(buildStdoutHandler(o.handlerFunc, x.Stdout, env, lvl)))
		case *corev1.Log_LogBackend_File:
			h, closer := buildFileHandler(o.handlerFunc, x.File, lvl)
			if h != nil {
				handlers = append(handlers, wrapTraceContext(h))
				if closer != nil {
					closers = append(closers, closer)
				}
			}
		case *corev1.Log_LogBackend_Otel:
			transport, ok := otelTransports[i]
			if !ok {
				continue
			}
			h, closer, err := buildOtelHandler(transport, bc.GetApp(), lvl)
			if err != nil {
				_ = closeAll(context.Background(), closers)
				return nil, nil, fmt.Errorf("logger: backends[%d].otel: %w", i, err)
			}
			handlers = append(handlers, h)
			closers = append(closers, closer)
		case *corev1.Log_LogBackend_Noop:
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

func buildStdoutHandler(userFactory LogHandlerFunc, cfg *corev1.Log_StdoutBackend, env string, lvl slog.Level) slog.Handler {
	if userFactory != nil {
		return userFactory(os.Stdout, lvl)
	}
	return defaultStdoutHandler(cfg, env, lvl)
}

func defaultStdoutHandler(cfg *corev1.Log_StdoutBackend, env string, lvl slog.Level) slog.Handler {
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

func resolveStdoutJSON(cfg *corev1.Log_StdoutBackend, env string) bool {
	if cfg != nil {
		switch cfg.GetFormat() {
		case corev1.Log_LOG_FORMAT_JSON:
			return true
		case corev1.Log_LOG_FORMAT_TEXT:
			return false
		}
	}
	return env != "dev" && env != ""
}

// --- helpers ---

func envOf(bc *corev1.Bootstrap) string {
	if bc == nil || bc.GetApp() == nil || bc.GetApp().GetEnv() == "" {
		return "dev"
	}
	return bc.GetApp().GetEnv()
}

func logCfgOf(bc *corev1.Bootstrap) *corev1.Log {
	if bc == nil || bc.GetObs().GetLog() == nil {
		return &corev1.Log{}
	}
	return bc.GetObs().GetLog()
}

func levelOf(lc *corev1.Log) slog.Level {
	switch lc.GetLevel() {
	case corev1.Log_LOG_LEVEL_DEBUG:
		return slog.LevelDebug
	case corev1.Log_LOG_LEVEL_WARN:
		return slog.LevelWarn
	case corev1.Log_LOG_LEVEL_ERROR:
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

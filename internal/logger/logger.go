package logger

import (
	"context"
	"log"
	"log/slog"
	"os"
	"time"

	"github.com/getsentry/sentry-go"
	slogmulti "github.com/samber/slog-multi"
	slogsentry "github.com/samber/slog-sentry/v2"

	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

const sentryFlushTimeout = 2 * time.Second

// Log is the global logger instance
//
//nolint:gochecknoglobals // Process-wide logger singleton used by slog.SetDefault.
var Log *slog.Logger

// Init initializes the global logger based on environment
// Development: Text format with Debug level
// Production: JSON format with Info level
// Optionally sends errors to Sentry for error tracking
//
// Every stdout line carries service and env, plus trace_id and span_id when the
// log call's context holds a span (docs/features/logging.md).
func Init(isDev bool, sentryDSN, service, env string) {
	var (
		level     slog.Level
		handlers  []slog.Handler
		sentryErr error
	)

	// Base handler for stdout (always enabled)

	if isDev {
		level = slog.LevelDebug
		handlers = append(handlers, slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
			Level: level,
		}))
	} else {
		level = slog.LevelInfo
		handlers = append(handlers, slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
			Level: level,
		}))
	}

	handlers[0] = telemetry.NewLogHandler(handlers[0], service, env)

	// Optional Sentry handler (sends errors only)
	if sentryDSN != "" {
		sentryErr = sentry.Init(sentry.ClientOptions{
			Dsn:              sentryDSN,
			TracesSampleRate: 1.0,
		})
		if sentryErr == nil {
			// The same service, env and trace ids as the line on stdout.
			handlers = append(handlers, telemetry.NewLogHandler(slogsentry.Option{
				Level: slog.LevelError,
			}.NewSentryHandler(), service, env))
		}
	}

	// Use multi-handler if we have multiple, otherwise use single
	var handler slog.Handler
	if len(handlers) > 1 {
		handler = slogmulti.Fanout(handlers...)
	} else {
		handler = handlers[0]
	}

	handler = contextHandler{Handler: handler}

	Log = slog.New(handler)
	slog.SetDefault(Log)

	if sentryErr != nil {
		// The error can quote the DSN, which holds a key.
		slog.Warn("sentry not started; errors stay in the log only", "error_kind", telemetry.ErrorKind(sentryErr))
	}
}

// Flush waits, for at most two seconds, until errors on their way to Sentry are
// sent. Call it last before the process exits, or the error that stopped the
// process can be lost. Without Sentry it does nothing.
func Flush() {
	sentry.Flush(sentryFlushTimeout)
}

// StdLogger is a standard library logger for a package that can only print
// plain text. Each of its lines becomes one line with the fixed message and the
// text, cleaned (logtext), in detail.
func StdLogger(message string, level slog.Level) *log.Logger {
	return log.New(lineWriter{message: message, level: level}, "", 0)
}

type lineWriter struct {
	message string
	level   slog.Level
}

func (w lineWriter) Write(line []byte) (int, error) {
	slog.Log(context.Background(), w.level, w.message, "detail", logtext.Text(string(line)))

	return len(line), nil
}

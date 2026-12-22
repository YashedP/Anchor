package logger

import (
	"log/slog"
	"os"

	"github.com/getsentry/sentry-go"
	slogmulti "github.com/samber/slog-multi"
	slogsentry "github.com/samber/slog-sentry/v2"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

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
		level    slog.Level
		handlers []slog.Handler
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
		err := sentry.Init(sentry.ClientOptions{
			Dsn:              sentryDSN,
			TracesSampleRate: 1.0,
		})
		if err == nil {
			handlers = append(handlers, slogsentry.Option{
				Level: slog.LevelError,
			}.NewSentryHandler())

			// Test Sentry connection
			sentry.CaptureMessage("Sentry initialized successfully")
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
}

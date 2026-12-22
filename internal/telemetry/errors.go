package telemetry

import (
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
)

// errorLogInterval spaces out export-failure lines. A Collector that is down
// fails every batch, and one line a minute says so without flooding the logs.
const errorLogInterval = time.Minute

// logLimiter lets one line through per errorLogInterval and counts the rest.
type logLimiter struct {
	mu         sync.Mutex
	lastLogged time.Time
	suppressed int
}

// allow reports whether a line may be logged now, and how many were held back
// since the last one.
func (l *logLimiter) allow() (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	if !l.lastLogged.IsZero() && now.Sub(l.lastLogged) < errorLogInterval {
		l.suppressed++

		return 0, false
	}

	suppressed := l.suppressed
	l.suppressed = 0
	l.lastLogged = now

	return suppressed, true
}

type errorHandler struct {
	logLimiter
}

var _ otel.ErrorHandler = (*errorHandler)(nil)

func newErrorHandler() *errorHandler {
	return &errorHandler{}
}

// Handle logs an SDK or export failure as a warning. The data is dropped and
// the app carries on.
func (h *errorHandler) Handle(err error) {
	if err == nil {
		return
	}

	suppressed, ok := h.allow()
	if !ok {
		return
	}

	slog.Warn("telemetry dropped", "error", err.Error(), "suppressed", suppressed)
}

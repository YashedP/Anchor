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

type errorHandler struct {
	mu         sync.Mutex
	lastLogged time.Time
	suppressed int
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

	h.mu.Lock()

	now := time.Now()
	if !h.lastLogged.IsZero() && now.Sub(h.lastLogged) < errorLogInterval {
		h.suppressed++
		h.mu.Unlock()

		return
	}

	suppressed := h.suppressed
	h.suppressed = 0
	h.lastLogged = now
	h.mu.Unlock()

	slog.Warn("telemetry dropped", "error", err.Error(), "suppressed", suppressed)
}

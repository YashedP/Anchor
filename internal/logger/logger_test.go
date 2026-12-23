package logger_test

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/logger"
	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
)

// Hypothesis: a package that prints plain text changes the message each time, or
// carries a secret or a second line into the log.
//
//nolint:paralleltest // Replaces the process-wide logger.
func TestStdLoggerPrintsOneCleanLine(t *testing.T) {
	lines := logtest.Capture(t)

	logger.StdLogger("http server complaint", slog.LevelWarn).Printf("TLS handshake from %s\nGET /?token=%s", "192.0.2.1", "marker-value")

	lines.Expect("http server complaint", map[string]any{"level": "WARN"})

	if text := lines.String(); strings.Contains(text, "marker-value") || strings.Count(text, "\n") != 1 {
		t.Errorf("logged %q", text)
	}
}

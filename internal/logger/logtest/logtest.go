// Package logtest reads what the code under test logged. It is for tests only.
package logtest

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// Lines holds the captured lines.
type Lines struct {
	tb testing.TB

	mu     sync.Mutex
	buffer bytes.Buffer
}

// Capture makes every line logged until the test ends, debug ones included, go
// to the returned Lines. It replaces the process-wide logger, so the test cannot
// run in parallel.
func Capture(tb testing.TB) *Lines {
	tb.Helper()

	lines := &Lines{tb: tb}
	previous := slog.Default()

	slog.SetDefault(slog.New(telemetry.NewLogHandler(
		slog.NewJSONHandler(lines, &slog.HandlerOptions{Level: slog.LevelDebug}), "test", "development")))
	tb.Cleanup(func() { slog.SetDefault(previous) })

	return lines
}

// Write takes one line from the logger.
func (l *Lines) Write(line []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buffer.Write(line) //nolint:wrapcheck // A buffer's Write never fails.
}

// String is everything logged, as it was printed.
func (l *Lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buffer.String()
}

// With returns the lines that have the message, each as its fields.
func (l *Lines) With(message string) []map[string]any {
	l.tb.Helper()

	var found []map[string]any

	for raw := range strings.Lines(l.String()) {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			l.tb.Fatalf("log line %q is not JSON: %v", raw, err)
		}

		if line["msg"] == message {
			found = append(found, line)
		}
	}

	return found
}

// Expect fails the test unless exactly one line has the message, and that line
// has these fields. A nil value means the field must be absent.
func (l *Lines) Expect(message string, fields map[string]any) {
	l.tb.Helper()

	found := l.With(message)
	if len(found) != 1 {
		l.tb.Errorf("%d lines %q in:\n%s", len(found), message, l)

		return
	}

	for key, want := range fields {
		if found[0][key] != want {
			l.tb.Errorf("%q: %s = %v, want %v", message, key, found[0][key], want)
		}
	}
}

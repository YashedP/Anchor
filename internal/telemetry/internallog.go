package telemetry

import (
	"log/slog"
	"slices"

	"github.com/go-logr/logr"
)

// warnVerbosity is the logr verbosity OpenTelemetry uses for its warnings.
// Its info lines use 4 and its debug lines 8; both are left out.
const warnVerbosity = 1

// internalLogSink sends OpenTelemetry's own diagnostics through slog. Without
// it the SDK prints plain-text lines on stderr, which reach Docker's log with
// no level and no service field.
//
// Errors and warnings both become warn lines, spaced out like export
// failures: a telemetry problem is never an application error.
type internalLogSink struct {
	limit  *logLimiter
	name   string
	values []any
}

var _ logr.LogSink = internalLogSink{}

func newInternalLogger() logr.Logger {
	return logr.New(internalLogSink{limit: &logLimiter{}})
}

func (internalLogSink) Init(logr.RuntimeInfo) {}

func (internalLogSink) Enabled(level int) bool {
	return level <= warnVerbosity
}

func (s internalLogSink) Info(level int, msg string, keysAndValues ...any) {
	if !s.Enabled(level) {
		return
	}

	s.warn(msg, keysAndValues)
}

func (s internalLogSink) Error(err error, msg string, keysAndValues ...any) {
	if err != nil {
		keysAndValues = append([]any{"error", err.Error()}, keysAndValues...)
	}

	s.warn(msg, keysAndValues)
}

//nolint:ireturn // The logr.LogSink interface fixes this signature.
func (s internalLogSink) WithValues(keysAndValues ...any) logr.LogSink {
	s.values = append(slices.Clip(s.values), keysAndValues...)

	return s
}

//nolint:ireturn // The logr.LogSink interface fixes this signature.
func (s internalLogSink) WithName(name string) logr.LogSink {
	if s.name != "" {
		name = s.name + "/" + name
	}

	s.name = name

	return s
}

func (s internalLogSink) warn(msg string, keysAndValues []any) {
	suppressed, ok := s.limit.allow()
	if !ok {
		return
	}

	args := make([]any, 0, len(s.values)+len(keysAndValues)+6) //nolint:mnd // Room for the three fixed pairs below.
	args = append(args, "detail", msg)

	if s.name != "" {
		args = append(args, "component", s.name)
	}

	args = append(args, s.values...)
	args = append(args, keysAndValues...)
	args = append(args, "suppressed", suppressed)

	slog.Warn("telemetry internal", args...)
}

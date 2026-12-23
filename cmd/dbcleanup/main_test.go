package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/service"
)

var (
	errStatement = errors.New("statement failed")
	errPool      = errors.New("connection busy")
)

// Hypothesis: a pool that could not be closed is logged nowhere when the
// cleanup failed too, or a failed cleanup is logged a second time.
//
//nolint:paralleltest // Replaces the process-wide logger.
func TestEveryFailureIsLoggedOnce(t *testing.T) {
	for name, test := range map[string]struct {
		cleanup, closing error
		lines            int
	}{
		"neither":      {nil, nil, 0},
		"cleanup only": {errStatement, nil, 0}, // Logged inside the run.
		"close only":   {nil, errPool, 1},
		"both":         {errStatement, errPool, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var lines bytes.Buffer

			previous := slog.Default()

			slog.SetDefault(slog.New(slog.NewJSONHandler(&lines, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			err := finish(test.cleanup, test.closing)
			if err != nil {
				logFailure(err)
			}

			for _, want := range []error{test.cleanup, test.closing} {
				if want != nil && !errors.Is(err, want) {
					t.Errorf("finish() = %v, want %v in it", err, want)
				}
			}

			logged := lines.String()
			if strings.Count(logged, "\n") != test.lines || strings.Count(logged, errPool.Error()) != test.lines ||
				strings.Contains(logged, errStatement.Error()) {
				t.Errorf("logged %q, want %d lines about the pool alone", logged, test.lines)
			}
		})
	}
}

// Hypothesis: a failed cleanup says it finished, or one stopped by a deploy
// raises an error.
//
//nolint:paralleltest // Replaces the process-wide logger.
func TestCleanupLineSaysHowTheRunEnded(t *testing.T) {
	stopped, stop := context.WithCancel(t.Context())
	stop()

	late, cancel := context.WithTimeout(t.Context(), -time.Second)
	defer cancel()

	for name, test := range map[string]struct {
		ctx  context.Context //nolint:containedctx // A test table.
		err  error
		want string
	}{
		"finished":    {t.Context(), nil, `"level":"INFO","msg":"database cleanup run finished"`},
		"failed":      {t.Context(), errStatement, `"level":"ERROR","msg":"database cleanup failed"`},
		"interrupted": {stopped, errStatement, `"level":"INFO","msg":"database cleanup interrupted"`},
		"timed out":   {late, errStatement, `"level":"ERROR","msg":"database cleanup failed"`},
	} {
		t.Run(name, func(t *testing.T) {
			var lines bytes.Buffer

			previous := slog.Default()

			slog.SetDefault(slog.New(slog.NewJSONHandler(&lines, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			logCleanup(test.ctx, service.DatabaseCleanupResult{}, time.Second, test.err)

			if logged := lines.String(); strings.Count(logged, "\n") != 1 || !strings.Contains(logged, test.want) {
				t.Errorf("logged %s, want one line with %s", logged, test.want)
			}
		})
	}
}

package db

import (
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/pressly/goose/v3"

	"github.com/YashedP/go-boilerplate/internal/logger/logtext"
)

// gooseLogger turns the sentences goose prints into structured lines, and keeps
// what the migration's own summary line says. goose has one logger for the whole
// process, so a new one is set for each run.
type gooseLogger struct {
	applied int
	version any
}

var _ goose.Logger = (*gooseLogger)(nil)

// Printf handles goose's format strings, which are fixed, not the text made
// from them. One this package does not know becomes a line of its own.
func (l *gooseLogger) Printf(format string, values ...any) {
	const perMigration = 2 // The file and how long it took.

	switch {
	case strings.HasPrefix(format, "OK ") && len(values) == perMigration:
		l.applied++

		slog.Info("migration run", "file", fmt.Sprint(values[0]), "took", fmt.Sprint(values[1]))
	case strings.HasPrefix(format, "EMPTY ") && len(values) == perMigration:
		l.applied++

		slog.Info("migration run", "file", fmt.Sprint(values[0]), "took", fmt.Sprint(values[1]), "empty", true)
	case strings.HasPrefix(format, "goose: ") && strings.Contains(format, "version: %d") && len(values) == 1:
		l.version = values[0]
	default:
		slog.Info("migration tool message", "detail", logtext.Text(fmt.Sprintf(format, values...)))
	}
}

// Fatalf ends the process, as goose expects of it.
func (l *gooseLogger) Fatalf(format string, values ...any) {
	slog.Error("migration tool failed", "detail", logtext.Text(fmt.Sprintf(format, values...)))
	os.Exit(1)
}

//nolint:paralleltest,testpackage // Migration tests mutate goose package-level state and the process-wide logger.
package db

import (
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/logger/logtest"
)

// Hypothesis: goose prints changing sentences, or plain text, around the logger,
// or the summary does not say which version the database is at.
func TestMigrationsLogFixedMessages(t *testing.T) {
	database := openSQLiteMigrationDB(t)
	lines := logtest.Capture(t)

	for range 2 {
		if err := RunMigrations(database, "sqlite"); err != nil {
			t.Fatalf("RunMigrations() error = %v", err)
		}
	}

	applied, summaries := lines.With("migration run"), lines.With("migrations completed successfully")
	if len(applied) == 0 || len(summaries) != 2 {
		t.Fatalf("logged:\n%s", lines)
	}

	if file, _ := applied[0]["file"].(string); !strings.HasSuffix(file, ".sql") {
		t.Errorf("file = %v", applied[0]["file"])
	}

	if summaries[0]["applied"] != float64(len(applied)) || summaries[1]["applied"] != 0.0 ||
		summaries[0]["version"] == nil || summaries[0]["version"] != summaries[1]["version"] {
		t.Errorf("summaries = %v", summaries)
	}

	if strings.Count(lines.String(), "\n") != len(applied)+len(summaries) || strings.Contains(lines.String(), "goose:") {
		t.Errorf("other lines in:\n%s", lines)
	}
}

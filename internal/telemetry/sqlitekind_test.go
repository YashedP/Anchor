//nolint:testpackage,paralleltest // Uses the process-wide tracer provider and the package's test helpers.
package telemetry

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"go.opentelemetry.io/otel/codes"
)

type codedError struct{}

func (codedError) Error() string { return "UNIQUE constraint failed" }
func (codedError) Code() int     { return 2067 }

// Hypothesis: a failed SQLite statement is named by its Go type alone, by its
// text, or by a code that moves with the wording.
func TestSQLiteErrorsHaveStableKinds(t *testing.T) {
	sdk := installInMemory(t)

	for name, test := range map[string]struct{ prepare, fail string }{
		"sqlite_constraint_unique":      {"INSERT INTO t (id, u) VALUES (1, 'a')", "INSERT INTO t (id, u) VALUES (2, 'a')"},
		"sqlite_constraint_primary_key": {"INSERT INTO t (id, u) VALUES ('k', 'a')", "INSERT INTO t (id, u) VALUES ('k', 'b')"},
		"sqlite_constraint_not_null":    {"", "INSERT INTO t (id, u) VALUES (1, NULL)"},
		"sqlite_constraint_check":       {"", "INSERT INTO t (id, u, c) VALUES (1, 'a', -1)"},
		"sqlite_constraint_foreign_key": {"PRAGMA foreign_keys = ON", "INSERT INTO t (id, u, p) VALUES (1, 'a', 'nobody')"},
		"sqlite_readonly":               {"PRAGMA query_only = ON", "INSERT INTO t (id, u) VALUES (1, 'a')"},
		"sqlite_full":                   {"PRAGMA max_page_count = 1", "INSERT INTO t (id, u) VALUES (1, hex(zeroblob(100000)))"},
		"sqlite_error":                  {"", "SELECT nothing FROM nowhere"},
	} {
		t.Run(name, func(t *testing.T) {
			database := openTestDB(t)
			exec(t, database, "CREATE TABLE t (id TEXT PRIMARY KEY, u TEXT NOT NULL UNIQUE, c INTEGER CHECK (c > 0), p TEXT REFERENCES t (id))")
			exec(t, database, test.prepare)
			sdk.spans.Reset()

			ctx, root := Tracer().Start(t.Context(), "root")
			_, err := database.ExecContext(ctx, test.fail)

			root.End()

			if kind := ErrorKind(fmt.Errorf("wrapped: %w", err)); kind != name || SQLiteKind(err) != name {
				t.Errorf("ErrorKind(%v) = %q, want %q", err, kind, name)
			}

			span := sdk.endedSpans(t)[0]
			if kind, _ := spanAttribute(span, "error.type"); kind != name || span.Status.Code != codes.Error {
				t.Errorf("the statement's error.type = %q, status %v", kind, span.Status)
			}
		})
	}

	// The same number from something that is not SQLite means nothing.
	if kind := SQLiteKind(codedError{}); kind != "" {
		t.Errorf("SQLiteKind() of a foreign error = %q", kind)
	}

	// The codes with no easy way to cause them.
	for code, want := range map[int]string{5: "busy", 517: "busy", 6: "locked", 262: "locked", 9: "interrupt", 11: "corrupt", 23: "23"} {
		if got := sqlitePrimaryName(code & sqlitePrimaryCode); got != want {
			t.Errorf("code %d = %q, want %q", code, got, want)
		}
	}
}

func TestSQLiteFileTroubleHasItsKind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")

	holder := openFile(t, path)
	exec(t, holder, "CREATE TABLE t (id INTEGER)")
	exec(t, holder, "BEGIN IMMEDIATE")

	if _, err := openFile(t, path).ExecContext(t.Context(), "INSERT INTO t VALUES (1)"); ErrorKind(err) != "sqlite_busy" {
		t.Errorf("ErrorKind(%v) = %q, want sqlite_busy", err, ErrorKind(err))
	}

	garbage := filepath.Join(t.TempDir(), "garbage.db")
	if err := os.WriteFile(garbage, fmt.Appendf(nil, "%04096d", 7), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := openFile(t, garbage).ExecContext(t.Context(), "SELECT id FROM t"); ErrorKind(err) != "sqlite_not_a_database" {
		t.Errorf("ErrorKind(%v) = %q, want sqlite_not_a_database", err, ErrorKind(err))
	}
}

func openFile(t *testing.T, path string) *sql.DB {
	t.Helper()

	database, err := OpenDB("sqlite", path)
	if err != nil {
		t.Fatalf("OpenDB() error = %v", err)
	}

	database.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = database.Close() })

	return database
}

func exec(t *testing.T, database *sql.DB, statement string) {
	t.Helper()

	if _, err := database.ExecContext(context.Background(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

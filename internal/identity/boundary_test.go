package identity_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// identityTables are the tables only internal/identity/store may name in SQL.
// Foreign keys in migrations are out of scope: product tables reference
// users(id), and the schema stays one database.
//
//nolint:gochecknoglobals // Fixed ownership list shared by the boundary tests.
var identityTables = []string{
	"users",
	"sessions",
	"superseded_refresh_tokens",
	"email_auth_challenges",
	"auth_grants",
	"auth_identities",
}

// productDirs hold product and HTTP code, which reaches identity tables only
// through internal/identity.
//
//nolint:gochecknoglobals // Fixed directory list shared by the boundary tests.
var productDirs = []string{"../repository", "../service", "../handler", "../middleware"}

var createTablePattern = regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?"?([a-z_][a-z0-9_]*)`)

// TestProductCodeNamesNoIdentityTable fails when product SQL names an
// identity-owned table.
func TestProductCodeNamesNoIdentityTable(t *testing.T) {
	t.Parallel()

	pattern := tableReferencePattern(identityTables)
	for _, dir := range productDirs {
		for _, finding := range sqlTableReferences(t, dir, pattern) {
			t.Errorf("product SQL names an identity table: %s", finding)
		}
	}
}

// TestIdentityCodeNamesNoProductTable fails when identity SQL names a
// product table. Product tables are every migration table identity does not
// own.
func TestIdentityCodeNamesNoProductTable(t *testing.T) {
	t.Parallel()

	created := migrationTables(t)
	for _, table := range identityTables {
		if !slices.Contains(created, table) {
			t.Fatalf("identity table %q is not created by any migration", table)
		}
	}

	var productTables []string

	for _, table := range created {
		if !slices.Contains(identityTables, table) {
			productTables = append(productTables, table)
		}
	}

	if len(productTables) == 0 {
		t.Fatal("no product tables found in migrations")
	}

	for _, finding := range sqlTableReferences(t, ".", tableReferencePattern(productTables)) {
		t.Errorf("identity SQL names a product table: %s", finding)
	}
}

func TestTableReferencePattern(t *testing.T) {
	t.Parallel()

	pattern := tableReferencePattern([]string{"users", "sessions"})
	matches := []string{
		"SELECT id FROM users WHERE id = $1",
		"select 1 from\n\t\tusers",
		"DELETE FROM sessions WHERE id = $1",
		"INSERT INTO users (id) VALUES ($1)",
		"UPDATE sessions SET last_seen_at = $1",
		"SELECT g.id FROM goals g JOIN users u ON u.id = g.user_id",
		`SELECT 1 FROM "users"`,
		"DROP TABLE sessions",
	}
	misses := []string{
		"user not found",
		"update the session row",
		"SELECT id FROM user_sessions",
		"SELECT id FROM users_archive",
		"SELECT user_id FROM subscriptions WHERE id = $1",
		"remove the user's sessions",
	}

	for _, query := range matches {
		if !pattern.MatchString(query) {
			t.Errorf("pattern did not match %q", query)
		}
	}

	for _, query := range misses {
		if pattern.MatchString(query) {
			t.Errorf("pattern matched %q", query)
		}
	}
}

// tableReferencePattern matches a table named in SQL position, after FROM,
// JOIN, INTO, UPDATE, TABLE, or REFERENCES.
func tableReferencePattern(tables []string) *regexp.Regexp {
	quoted := make([]string, 0, len(tables))
	for _, table := range tables {
		quoted = append(quoted, regexp.QuoteMeta(table))
	}

	return regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE|TABLE|REFERENCES)\s+"?(?:` + strings.Join(quoted, "|") + `)\b`)
}

// sqlTableReferences scans string literals in non-test Go files under dir,
// so comments and identifiers never count as SQL.
func sqlTableReferences(t *testing.T, dir string, pattern *regexp.Regexp) []string {
	t.Helper()

	var findings []string

	scanned := 0

	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		scanned++
		fileSet := token.NewFileSet()

		file, err := parser.ParseFile(fileSet, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}

		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if ok && literal.Kind == token.STRING && pattern.MatchString(literal.Value) {
				findings = append(findings, fileSet.Position(literal.Pos()).String()+": "+pattern.FindString(literal.Value))
			}

			return true
		})

		return nil
	})
	if err != nil {
		t.Fatalf("scan %s: %v", dir, err)
	}

	if scanned == 0 {
		t.Fatalf("no Go files scanned under %s", dir)
	}

	return findings
}

// migrationTables returns every table the SQLite and PostgreSQL migrations
// create.
func migrationTables(t *testing.T) []string {
	t.Helper()

	var tables []string

	for _, dialect := range []string{"sqlite", "postgres"} {
		dir := filepath.Join("..", "db", "migrations", dialect)

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read migrations: %v", err)
		}

		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".sql") {
				continue
			}

			contents, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				t.Fatalf("read migration: %v", err)
			}

			for _, match := range createTablePattern.FindAllStringSubmatch(string(contents), -1) {
				table := strings.ToLower(match[1])
				if !slices.Contains(tables, table) {
					tables = append(tables, table)
				}
			}
		}
	}

	return tables
}

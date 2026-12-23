package guidetest_test

import (
	"go/ast"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/YashedP/Anchor/internal/guidetest"
	queues "github.com/YashedP/Anchor/internal/repository"
)

// The marks of the tables only Anchor's guide has.
const (
	tableOutcomes = "outcomes"
	tableLines    = "log-lines"
	tableQueues   = "backlog-queues"
)

// Hypothesis: an outcome, a reason, a line, a queue or an error kind of Anchor's is
// recorded and not explained, or explained and gone. The guide's reader has no code
// to look it up in.
func TestAnchorsTablesMatchTheCode(t *testing.T) {
	t.Parallel()

	files := guidetest.Parse(t, repository, []string{"internal/service", "internal/repository", "internal/middleware"})
	words := func(table string, columns ...int) []string {
		rows := guidetest.Tables(t, repository, []string{guidePath}, table)
		found := make([]string, 0, len(rows))

		for _, row := range rows {
			for _, column := range columns {
				found = append(found, row.Words(column)...)
			}
		}

		return found
	}

	same(t, tableOutcomes, words(tableOutcomes, 1, 2), constantsOf(files, "outcome", "deliveryOutcome", "reason"))
	same(t, tableLines, words(tableLines, 0), anchorLines(files))
	same(t, tableQueues, words(tableQueues, 0), queues.BacklogQueues())

	documented := words(guidetest.TableErrorKinds, 0)
	for _, kind := range errorKinds(t) {
		if !slices.Contains(documented, kind) {
			t.Errorf("the error kind %q is not in the guide", kind)
		}
	}
}

func same(t *testing.T, table string, documented, recorded []string) {
	t.Helper()

	for _, name := range recorded {
		if !slices.Contains(documented, name) {
			t.Errorf("%q is recorded and not in the table %s", name, table)
		}
	}

	for _, name := range documented {
		if !slices.Contains(recorded, name) {
			t.Errorf("the table %s has %q, which nothing records", table, name)
		}
	}
}

// constantsOf are the values of the constants of internal/service whose names begin
// with one of prefixes and a capital letter.
func constantsOf(files []*guidetest.File, prefixes ...string) []string {
	named := regexp.MustCompile("^(" + strings.Join(prefixes, "|") + ")[A-Z]")
	values := map[string]bool{}

	for _, file := range files {
		if file.Syntax.Name.Name != "service" {
			continue
		}

		ast.Inspect(file.Syntax, func(node ast.Node) bool {
			spec, ok := node.(*ast.ValueSpec)
			if !ok {
				return true
			}

			for i, name := range spec.Names {
				if i < len(spec.Values) && named.MatchString(name.Name) {
					if text, ok := guidetest.Literal(spec.Values[i]); ok {
						values[text] = true
					}
				}
			}

			return true
		})
	}

	return slices.Sorted(maps.Keys(values))
}

// anchorLines are the messages of Anchor's own lines: every text of the code that
// begins like one, written at any level but DEBUG, whether it is passed to slog at
// once or through a variable.
func anchorLines(files []*guidetest.File) []string {
	message := regexp.MustCompile(`^(Anchor|Pushover) [a-zA-Z]+ .*[a-z]$|^api key refused$`)
	lines := map[string]bool{}

	for _, file := range files {
		// Only where lines are written: a handler's texts are answers.
		quiet := map[string]bool{}

		file.Calls(func(call *ast.CallExpr, _, name string) {
			// Not a line of production, or no line at all.
			if name != "DebugContext" && name != "New" && name != "Errorf" && name != "Error" {
				return
			}

			for _, argument := range call.Args {
				if text, ok := guidetest.Literal(argument); ok {
					quiet[text] = true
				}
			}
		})

		ast.Inspect(file.Syntax, func(node ast.Node) bool {
			// The title of the connection test, which is sent and not written.
			if field, ok := node.(*ast.KeyValueExpr); ok {
				if name, ok := field.Key.(*ast.Ident); ok && name.Name == "Title" {
					return false
				}
			}

			if literal, ok := node.(*ast.BasicLit); ok {
				if text, ok := guidetest.Literal(literal); ok && message.MatchString(text) && !quiet[text] {
					lines[text] = true
				}
			}

			return true
		})
	}

	return slices.Sorted(maps.Keys(lines))
}

// errorKinds are the words workErrorKind has for errors that are Anchor's own.
func errorKinds(t *testing.T) []string {
	t.Helper()

	var kinds []string

	for _, file := range guidetest.Parse(t, repository, []string{"internal/service"}) {
		if filepath.Base(file.Path) != "worker_telemetry.go" {
			continue
		}

		for _, declaration := range file.Syntax.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Name.Name != "workErrorKind" {
				continue
			}

			ast.Inspect(function, func(node ast.Node) bool {
				if row, ok := node.(*ast.CompositeLit); ok && row.Type == nil && len(row.Elts) == 2 {
					if kind, ok := file.Text(row.Elts[1]); ok {
						kinds = append(kinds, kind)
					}
				}

				return true
			})
		}
	}

	if len(kinds) == 0 {
		t.Error("workErrorKind has no words of its own any more")
	}

	return kinds
}

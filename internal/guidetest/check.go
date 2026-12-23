package guidetest

import (
	"go/ast"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/decision"
)

// The marks of the tables Check reads (Tables).
const (
	TableRoots      = "trace-roots"
	TableSpans      = "spans"
	TableAttributes = "span-attributes"
	TableLine       = "request-line"
	TableProblems   = "problem-codes"
	TableWaits      = "wait-reasons"
	TableMetrics    = "metrics"
	TableErrorKinds = "error-kinds"
)

// library in a row's last cell says that a library records it, so it is not
// looked for in the app's code.
const library = "library"

// Guide says where an app's code and guide are.
type Guide struct {
	// Root is the repository, seen from the test's directory, such as "../..".
	Root string
	// Dirs hold the Go code. The default is internal and cmd.
	Dirs []string
	// Files are the Markdown files with the marked tables.
	Files []string
	// ProblemCalls and SpanCalls are functions of the app's own that take a
	// problem's code, or a span's name, and the position of that argument, from 0.
	ProblemCalls, SpanCalls map[string]int
	// RequestLineFile writes the request line. The default is
	// internal/middleware/logging.go.
	RequestLineFile string
}

// code is what the app's code records, by table.
type code struct {
	roots, spans, attributes, line, problems, waits, errorKinds map[string]bool
	// metrics are the labels of each metric.
	metrics map[string]map[string]bool
	// literals are all string literals and constants, to look an entry up in that no
	// call names directly.
	literals map[string]bool
}

// Check fails the test when a marked table of the guide and the code disagree, in
// either direction: a span, attribute, problem code, request-line field, wait
// reason, metric, label or error kind that is recorded and not in its table, or in
// its table and nowhere in the code.
//
// The first cell of a row names the entry in backquotes. An entry with a
// placeholder, such as `<METHOD> <route>`, is not checked, and neither is a row
// whose last cell is "library". In the metrics table the third cell has the
// labels.
func Check(tb testing.TB, guide Guide) {
	tb.Helper()

	if len(guide.Dirs) == 0 {
		guide.Dirs = []string{"internal", "cmd"}
	}

	if guide.RequestLineFile == "" {
		guide.RequestLineFile = "internal/middleware/logging.go"
	}

	found := scan(tb, guide)

	for _, table := range []struct {
		name string
		code map[string]bool
	}{
		{TableRoots, found.roots},
		{TableSpans, found.spans},
		{TableAttributes, found.attributes},
		{TableLine, found.line},
		{TableProblems, found.problems},
		{TableWaits, found.waits},
		{TableErrorKinds, found.errorKinds},
	} {
		rows := Tables(tb, guide.Root, guide.Files, table.name)
		compare(tb, table.name, entries(rows), table.code, found.literals)
	}

	checkMetrics(tb, Tables(tb, guide.Root, guide.Files, TableMetrics), found)
}

// entries are the names of a table, and whether the code must hold each.
func entries(rows []Row) map[string]bool {
	names := map[string]bool{}

	for _, row := range rows {
		for _, name := range row.Words(0) {
			names[name] = row.Cell(len(row)-1) != library && !strings.Contains(name, "<")
		}
	}

	return names
}

func compare(tb testing.TB, table string, documented, recorded, literals map[string]bool) {
	tb.Helper()

	for _, name := range slices.Sorted(maps.Keys(recorded)) {
		if _, ok := documented[name]; !ok {
			tb.Errorf("%q is recorded and not in the table %s", name, table)
		}
	}

	for _, name := range slices.Sorted(maps.Keys(documented)) {
		if documented[name] && !recorded[name] && !literals[name] {
			tb.Errorf("the table %s has %q, which is nowhere in the code", table, name)
		}
	}
}

func checkMetrics(tb testing.TB, rows []Row, found *code) {
	tb.Helper()

	const labelsColumn = 2

	recorded := map[string]bool{}
	for name := range found.metrics {
		recorded[name] = true
	}

	compare(tb, TableMetrics, entries(rows), recorded, found.literals)

	for _, row := range rows {
		for _, name := range row.Words(0) {
			labels, ok := found.metrics[name]
			if !ok {
				continue
			}

			documented := row.Words(labelsColumn)
			slices.Sort(documented)

			if want := slices.Sorted(maps.Keys(labels)); !slices.Equal(documented, want) {
				tb.Errorf("the metric %q has the labels %v, and the guide says %v", name, want, documented)
			}
		}
	}
}

func scan(tb testing.TB, guide Guide) *code {
	tb.Helper()

	found := &code{
		roots: map[string]bool{}, spans: map[string]bool{}, attributes: map[string]bool{}, line: map[string]bool{},
		problems: map[string]bool{}, waits: map[string]bool{}, errorKinds: map[string]bool{},
		metrics: map[string]map[string]bool{}, literals: map[string]bool{},
	}

	// Build tools and test helpers record nothing.
	for _, file := range Parse(tb, guide.Root, guide.Dirs, "internal/tools", "internal/guidetest", "decisiontest", "logtest", "cmd/openapicontract", "cmd/consumeriface") {
		found.calls(file, guide)
		found.declarations(file)

		if filepath.ToSlash(file.Path) == filepath.ToSlash(filepath.Join(guide.Root, guide.RequestLineFile)) {
			found.requestLine(file)
		}
	}

	return found
}

// calls takes what the calls of a file record.
func (c *code) calls(file *File, guide Guide) {
	take := func(into map[string]bool, call *ast.CallExpr, at int) {
		if at < len(call.Args) {
			if text, ok := file.Text(call.Args[at]); ok {
				into[text] = true
			}
		}
	}

	file.Calls(func(call *ast.CallExpr, qualifier, name string) {
		inAPI := qualifier == "api" || qualifier == "" && file.Syntax.Name.Name == "api"

		switch {
		case name == "RunJob":
			take(c.roots, call, 1)
		case slices.Contains([]string{"Phase", "StartClientCall", "StartClientSpan", "Start"}, name):
			take(c.spans, call, 1)
		case name == "RecordProblem", name == "NewProblem", name == "Error" && inAPI:
			take(c.problems, call, 1)
		case name == "Forbidden" && inAPI:
			take(c.problems, call, 0)
		}

		if at, ok := guide.ProblemCalls[name]; ok {
			take(c.problems, call, at)
		}

		if at, ok := guide.SpanCalls[name]; ok {
			take(c.spans, call, at)
		}
	})
}

// declarations takes what single functions and constants say: attributes and
// metrics, wait reasons, error kinds, and the code of a problem written out.
func (c *code) declarations(file *File) {
	for _, declaration := range file.Syntax.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok {
			c.function(file, function)
		}
	}

	ast.Inspect(file.Syntax, func(node ast.Node) bool {
		switch value := node.(type) {
		case *ast.BasicLit:
			if text, ok := Literal(value); ok {
				c.literals[text] = true
			}
		case *ast.ValueSpec:
			if typeName(value.Type) == "WaitReason" {
				for _, reason := range value.Values {
					if text, ok := Literal(reason); ok {
						c.waits[text] = true
					}
				}
			}
		case *ast.CompositeLit:
			if typeName(value.Type) == "Problem" {
				c.problemLiteral(file, value)
			}
		}

		return true
	})
}

func (c *code) problemLiteral(file *File, problem *ast.CompositeLit) {
	for _, element := range problem.Elts {
		if field, ok := element.(*ast.KeyValueExpr); ok {
			if name, ok := field.Key.(*ast.Ident); ok && name.Name == "Code" {
				if text, ok := file.Text(field.Value); ok {
					c.problems[text] = true
				}
			}
		}
	}
}

// function takes a function's attributes: labels if it writes to a metric, span
// attributes if not. So a function that does both is split in two.
func (c *code) function(file *File, function *ast.FuncDecl) {
	keys, metricNames, writesMetric := map[string]bool{}, []string{}, false

	callsIn(function, func(call *ast.CallExpr, qualifier, name string) {
		switch {
		case slices.Contains([]string{
			"Counter", "Histogram", "Int64Counter", "Float64Counter", "Int64Gauge", "Float64Gauge", "Float64Histogram", "Int64Histogram",
			"Int64UpDownCounter", "Float64UpDownCounter",
		}, name) && len(call.Args) > 1:
			writesMetric = true

			if text, ok := file.Text(call.Args[0]); ok {
				metricNames = append(metricNames, text)
			}
		case qualifier == "attribute" && len(call.Args) > 1:
			if text, ok := file.Text(call.Args[0]); ok {
				keys[text] = true
			}
		}
	})

	if !writesMetric {
		maps.Copy(c.attributes, keys)
	}

	for _, name := range metricNames {
		if c.metrics[name] == nil {
			c.metrics[name] = map[string]bool{}
		}

		maps.Copy(c.metrics[name], keys)
	}

	if function.Body != nil {
		c.errorKind(function)
	}
}

// errorKind takes the words telemetry.ErrorKind can return. They are the returns
// of three functions there.
func (c *code) errorKind(function *ast.FuncDecl) {
	prefix, ok := map[string]string{
		"connectionErrorKind":  "",
		"sqlitePrimaryName":    "sqlite_",
		"sqliteConstraintName": "sqlite_constraint_",
	}[function.Name.Name]
	if !ok {
		return
	}

	ast.Inspect(function, func(node ast.Node) bool {
		if result, ok := node.(*ast.ReturnStmt); ok && len(result.Results) == 1 {
			if text, ok := Literal(result.Results[0]); ok && text != "" {
				c.errorKinds[prefix+text] = true
				c.literals[prefix+text] = true
			}
		}

		return true
	})
}

// requestLine takes the fields of the request line: the lower_snake_case words in
// the functions that build it.
func (c *code) requestLine(file *File) {
	for _, declaration := range file.Syntax.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Name.Name != "RequestLogging" && function.Name.Name != "routeAttributes" {
			continue
		}

		ast.Inspect(function, func(node ast.Node) bool {
			if value, ok := node.(*ast.BasicLit); ok && value.Kind == token.STRING {
				if text, _ := Literal(value); decision.ValidName(text) {
					c.line[text] = true
				}
			}

			return true
		})
	}
}

func typeName(expr ast.Expr) string {
	switch value := expr.(type) {
	case *ast.Ident:
		return value.Name
	case *ast.SelectorExpr:
		return value.Sel.Name
	default:
		return ""
	}
}

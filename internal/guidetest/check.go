package guidetest

import (
	"go/ast"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/YashedP/Anchor/internal/decision"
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
	// ProblemCalls, SpanCalls and AttributeCalls are functions of the app's own that
	// take a problem's code, a span's name or a span attribute's key, and the
	// position of that argument, from 0.
	ProblemCalls, SpanCalls, AttributeCalls map[string]int
	// Elsewhere are names, by table, that are recorded in a way Check cannot see,
	// such as one put together from parts. For these alone it is enough that the
	// code has the name as a text of its own. Say why beside each.
	Elsewhere map[string][]string
	// RequestLineFile writes the request line. The default is
	// internal/middleware/logging.go.
	RequestLineFile string
}

// code is what the app's code records, by table.
type code struct {
	roots, spans, attributes, line, problems, waits, errorKinds map[string]bool
	// metrics are the labels of each metric.
	metrics map[string]map[string]bool
	// conventions are the attributes recorded through the semconv package, by the
	// name they have there (conventionName).
	conventions map[string]bool
	// literals are all string literals, for Guide.Elsewhere alone.
	literals map[string]bool
}

// Check fails the test when a marked table of the guide and the code disagree, in
// either direction: a name that is recorded and not in its table, or in its table
// and not recorded. A name counts as recorded only in the place its table is
// about, never because the same text is somewhere else in the code:
//
//   - trace-roots: the name given to telemetry.RunJob.
//   - spans: the name given to Phase, StartClientCall, StartClientSpan, a tracer's
//     Start, or one of SpanCalls.
//   - span-attributes: the key given to attribute.String and the like, to
//     attribute.Key, or to one of AttributeCalls, and the attributes of semconv, in
//     a function that writes no metric.
//   - request-line: the keys that reach the call with the message "http request" in
//     RequestLineFile, and those a log handler adds to every line. The three of
//     log/slog itself are not looked for.
//   - problem-codes: the code given to RecordProblem, api.NewProblem, api.Error,
//     api.Forbidden or one of ProblemCalls, or written as the Code of a Problem.
//   - wait-reasons: the constants of type WaitReason.
//   - metrics: the name given to Counter, Histogram and the like, with the attribute
//     keys of the same function as labels, and the metric of decisions as
//     decision.Configure named it.
//   - error-kinds: what the functions behind telemetry.ErrorKind return, and a
//     fixed word set as error.type.
//
// The reasons of decisions have a check of their own, against the registry
// (decisiontest.CheckVocabulary).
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
		documented := entries(Tables(tb, guide.Root, guide.Files, table.name))

		switch table.name {
		case TableAttributes:
			found.checkConventions(tb, documented)
		case TableLine:
			for _, field := range slogFields() {
				delete(documented, field)
			}
		}

		found.compare(tb, guide, table.name, documented, table.code)
	}

	checkMetrics(tb, guide, Tables(tb, guide.Root, guide.Files, TableMetrics), found)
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

func (c *code) compare(tb testing.TB, guide Guide, table string, documented, recorded map[string]bool) {
	tb.Helper()

	for _, name := range slices.Sorted(maps.Keys(recorded)) {
		if _, ok := documented[name]; !ok {
			tb.Errorf("%q is recorded and not in the table %s", name, table)
		}
	}

	for _, name := range slices.Sorted(maps.Keys(documented)) {
		if !documented[name] || recorded[name] || slices.Contains(guide.Elsewhere[table], name) && c.literals[name] {
			continue
		}

		tb.Errorf("the table %s has %q, which nothing records", table, name)
	}
}

// checkConventions reports the attributes of semconv that are not documented, and
// takes the documented ones as recorded.
func (c *code) checkConventions(tb testing.TB, documented map[string]bool) {
	tb.Helper()

	known := map[string]bool{}

	for name := range documented {
		if plain := conventionName(name); c.conventions[plain] {
			known[plain] = true
			c.attributes[name] = true
		}
	}

	for _, name := range slices.Sorted(maps.Keys(c.conventions)) {
		if !known[name] {
			tb.Errorf("the attribute of semconv %q is recorded and not in the table %s", name, TableAttributes)
		}
	}
}

// conventionName is an attribute's name as one word, which is the same for
// "http.request.method" and semconv.HTTPRequestMethodKey.
func conventionName(name string) string {
	return strings.ToLower(strings.NewReplacer(".", "", "_", "").Replace(strings.TrimSuffix(name, "Key")))
}

func checkMetrics(tb testing.TB, guide Guide, rows []Row, found *code) {
	tb.Helper()

	const labelsColumn = 2

	recorded := map[string]bool{}
	for name := range found.metrics {
		recorded[name] = true
	}

	found.compare(tb, guide, TableMetrics, entries(rows), recorded)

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
		metrics: map[string]map[string]bool{}, conventions: map[string]bool{}, literals: map[string]bool{},
	}

	// Build tools and test helpers record nothing.
	files := Parse(tb, guide.Root, guide.Dirs, "internal/tools", "internal/guidetest", "decisiontest", "logtest", "telemetrytest", "cmd/openapicontract", "cmd/consumeriface")
	for _, file := range files {
		found.calls(file, guide)
		found.declarations(file, guide)

		// The one metric whose name and labels are the app's configuration.
		if file.Syntax.Name.Name == "decision" {
			name, labels := decision.Metric()

			found.metrics[name] = map[string]bool{}
			for _, label := range labels {
				found.metrics[name][label] = true
			}
		}
	}

	if !requestLine(files, filepath.Join(guide.Root, guide.RequestLineFile), found.line) {
		tb.Errorf("no call in %s writes the line %q", guide.RequestLineFile, requestLineMessage)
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
func (c *code) declarations(file *File, guide Guide) {
	for _, function := range file.functions() {
		c.function(file, function, guide)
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
		case *ast.CallExpr:
			c.fixedErrorKind(file, value)

			// A key kept in a variable: attribute.Key("url.path").
			if key, ok := value.Fun.(*ast.SelectorExpr); ok && isPackage(key.X, "attribute") && key.Sel.Name == "Key" && len(value.Args) == 1 {
				if text, ok := file.Text(value.Args[0]); ok {
					c.attributes[text] = true
				}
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

// fixedErrorKind takes a kind that is set as error.type by name.
func (c *code) fixedErrorKind(file *File, call *ast.CallExpr) {
	if set, ok := call.Fun.(*ast.SelectorExpr); ok && set.Sel.Name == "String" && len(call.Args) == 1 && typeName(set.X) == "ErrorTypeKey" {
		if text, ok := file.Text(call.Args[0]); ok {
			c.errorKinds[text] = true
		}
	}
}

func isPackage(expr ast.Expr, name string) bool {
	qualifier, ok := expr.(*ast.Ident)

	return ok && qualifier.Name == name
}

// function takes a function's attributes: labels if it writes to a metric, span
// attributes if not. So a function that does both is split in two.
func (c *code) function(file *File, function *ast.FuncDecl, guide Guide) {
	keys, metricNames, writesMetric := map[string]bool{}, []string{}, false

	callsIn(function, func(call *ast.CallExpr, qualifier, name string) {
		at, attributeCall := guide.AttributeCalls[name]

		switch {
		case slices.Contains([]string{
			"Counter", "Histogram", "Int64Counter", "Float64Counter", "Int64Gauge", "Float64Gauge", "Float64Histogram", "Int64Histogram",
			"Int64UpDownCounter", "Float64UpDownCounter",
		}, name) && len(call.Args) > 1:
			writesMetric = true

			if text, ok := file.Text(call.Args[0]); ok {
				metricNames = append(metricNames, text)
			}
		case qualifier == "attribute" && slices.Contains([]string{
			"String", "Int", "Int64", "Bool", "Float64", "Stringer", "StringSlice", "IntSlice", "Int64Slice", "BoolSlice", "Float64Slice",
		}, name) && len(call.Args) > 1:
			for _, text := range file.texts(function, call.Args[0]) {
				keys[text] = true
			}
		case attributeCall && at < len(call.Args):
			for _, text := range file.texts(function, call.Args[at]) {
				keys[text] = true
			}
		}
	})

	if !writesMetric {
		maps.Copy(c.attributes, keys)
		c.semconv(function)
	}

	for _, name := range metricNames {
		if c.metrics[name] == nil {
			c.metrics[name] = map[string]bool{}
		}

		maps.Copy(c.metrics[name], keys)
	}

	c.errorKind(function)
}

// semconv takes the attributes a function names through the package semconv.
func (c *code) semconv(function *ast.FuncDecl) {
	ast.Inspect(function, func(node ast.Node) bool {
		if name, ok := node.(*ast.SelectorExpr); ok && isPackage(name.X, "semconv") && name.Sel.Name != "SchemaURL" {
			c.conventions[conventionName(name.Sel.Name)] = true
		}

		return true
	})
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
			}
		}

		return true
	})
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

package decisiontest

import (
	"go/ast"
	"slices"
	"strings"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/decision"
	"github.com/YashedP/go-boilerplate/internal/guidetest"
)

// TableName marks the table of kinds in a guide: <!-- table: decisions -->.
const TableName = "decisions"

// packageName is how call sites name internal/decision.
const packageName = "decision"

// Sources says where an app's code and guide are.
type Sources struct {
	// Root is the repository, seen from the test's directory, such as "../..".
	Root string
	// Dirs hold the Go code. The default is internal and cmd.
	Dirs []string
	// Guides are the Markdown files with a marked table of kinds.
	Guides []string
}

// CheckVocabulary fails the test when the app's call sites, its registry and its
// guide disagree: a kind or reason that is not registered, a reason built from
// data, a registered reason nothing gives or the guide does not explain in the
// column of its class, a word in the guide that is neither a reason nor a fact, or
// a fact whose key cannot be used. An app with kinds of its own calls
// decision.Configure first.
//
// The guide's table has the columns kind, meaning, notable reasons and routine
// reasons, with every name in backquotes.
func CheckVocabulary(tb testing.TB, sources Sources) {
	tb.Helper()

	if len(sources.Dirs) == 0 {
		sources.Dirs = []string{"internal", "cmd"}
	}

	found := findRecorded(tb, sources)

	rows := map[string][]guidetest.Row{}

	for _, row := range guidetest.Tables(tb, sources.Root, sources.Guides, TableName) {
		for _, kind := range row.Words(0) {
			rows[kind] = append(rows[kind], row)
		}
	}

	checkNames(tb)

	for _, definition := range decision.Definitions() {
		found.check(tb, definition, rows[string(definition.Kind)])
		delete(rows, string(definition.Kind))
	}

	for kind := range rows {
		tb.Errorf("the guide has a row for %q, which is not registered", kind)
	}
}

// checkNames holds the registry to its own rules.
func checkNames(tb testing.TB) {
	tb.Helper()

	kinds, routine := map[decision.Reason]int{}, map[decision.Reason]bool{}

	for _, definition := range decision.Definitions() {
		if !decision.ValidName(string(definition.Kind)) || definition.Meaning == "" {
			tb.Errorf("the kind %q needs a lower_snake_case name and a meaning", definition.Kind)
		}

		for _, reason := range slices.Concat(definition.Notable, definition.Routine) {
			if !decision.ValidName(string(reason)) {
				tb.Errorf("the reason %q is not lower_snake_case", reason)
			}

			kinds[reason]++
		}

		for _, reason := range definition.Routine {
			routine[reason] = true

			if slices.Contains(definition.Notable, reason) {
				tb.Errorf("%s %q is both routine and notable", definition.Kind, reason)
			}
		}
	}

	for reason := range routine {
		if kinds[reason] > 1 {
			tb.Errorf("%q is routine and has more than one kind, so its total could mean either", reason)
		}
	}
}

// recorded is what the call sites give: reasons by kind, and the facts' keys.
type recorded struct {
	reasons map[decision.Kind]map[decision.Reason]bool
	facts   map[string]bool
}

func findRecorded(tb testing.TB, sources Sources) recorded {
	tb.Helper()

	found := recorded{reasons: map[decision.Kind]map[decision.Reason]bool{}, facts: map[string]bool{}}

	constants := map[string]decision.Kind{}
	for _, kind := range decision.Kinds() {
		constants[constantName(kind)] = kind
	}

	for _, file := range guidetest.Parse(tb, sources.Root, sources.Dirs, "internal/decision") {
		file.Calls(func(call *ast.CallExpr, qualifier, name string) {
			if len(call.Args) == 0 {
				return
			}

			at := file.Set.Position(call.Pos())

			switch name {
			case "New", "Add", "AddOnce", "AddCount":
				if problem := found.note(call, constants, qualifier == packageName && name == "New"); problem != "" {
					tb.Errorf("%s: %s", at, problem)
				}
			case "Int", "Float", "Bool", "Seconds", "Time", "Name", "Path", "ID":
				if qualifier != packageName {
					return
				}

				key, _ := guidetest.Literal(call.Args[0])
				if !decision.ValidName(key) || decision.ReservedKey(key) {
					tb.Errorf("%s: %q cannot name a fact", at, key)
				}

				found.facts[key] = true
			}
		})
	}

	return found
}

// note takes one call that makes a note, and returns what is wrong with it. Other
// types have methods called Add too: only a call whose first argument is a kind's
// constant counts, unless it is decision.New itself.
func (r recorded) note(call *ast.CallExpr, constants map[string]decision.Kind, isNew bool) string {
	constant, qualifier := "", ""

	switch kind := call.Args[0].(type) {
	case *ast.SelectorExpr:
		constant = kind.Sel.Name
		if name, ok := kind.X.(*ast.Ident); ok {
			qualifier = name.Name
		}
	case *ast.Ident:
		constant = kind.Name
	}

	kind, known := constants[constant]

	switch {
	case !known && (isNew || qualifier == packageName):
		return "the kind " + constant + " is not a constant named like a registered kind"
	case !known || len(call.Args) == 1:
		return ""
	}

	reason, _ := guidetest.Literal(call.Args[1])
	if !decision.ValidName(reason) {
		return "the reason is not a lower_snake_case literal"
	}

	if r.reasons[kind] == nil {
		r.reasons[kind] = map[decision.Reason]bool{}
	}

	r.reasons[kind][decision.Reason(reason)] = true

	return ""
}

func (r recorded) check(tb testing.TB, definition decision.Definition, rows []guidetest.Row) {
	tb.Helper()

	const notableColumn, routineColumn = 2, 3

	kind, given := definition.Kind, r.reasons[definition.Kind]
	if len(rows) == 0 {
		tb.Errorf("the guide has no row for %s", kind)
	}

	for reason := range given {
		if !slices.Contains(definition.Notable, reason) && !slices.Contains(definition.Routine, reason) {
			tb.Errorf("%s is given the reason %q, which is not registered", kind, reason)
		}
	}

	for _, class := range []struct {
		name    string
		column  int
		reasons []decision.Reason
	}{{"notable", notableColumn, definition.Notable}, {"routine", routineColumn, definition.Routine}} {
		words := make([]string, 0, len(rows))
		for _, row := range rows {
			words = append(words, row.Words(class.column)...)
		}

		for _, reason := range class.reasons {
			if !given[reason] {
				tb.Errorf("%s has the reason %q, which nothing gives", kind, reason)
			}

			if !slices.Contains(words, string(reason)) {
				tb.Errorf("the guide does not explain %s %q in the column of the %s ones", kind, reason, class.name)
			}
		}

		for _, word := range words {
			if decision.ValidName(word) && !slices.Contains(class.reasons, decision.Reason(word)) && !r.facts[word] {
				tb.Errorf("the guide has %q among the %s reasons of %s, and it is neither one nor a fact", word, class.name, kind)
			}
		}
	}
}

// constantName is EventIgnored for event_ignored.
func constantName(kind decision.Kind) string {
	var name strings.Builder

	for word := range strings.SplitSeq(string(kind), "_") {
		if word != "" {
			name.WriteString(strings.ToUpper(word[:1]) + word[1:])
		}
	}

	return name.String()
}

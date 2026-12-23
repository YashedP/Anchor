package guidetest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// File is one parsed Go file of the app.
type File struct {
	Path   string
	Syntax *ast.File
	Set    *token.FileSet

	// constants are the string constants of the file's package.
	constants map[string]string
	// packages are the constants of every package, by the last part of its path.
	packages map[string]map[string]string
}

// Parse returns the app's Go files under dirs of root, without tests and without
// the packages whose path ends in one of skip.
func Parse(tb testing.TB, root string, dirs []string, skip ...string) []*File {
	tb.Helper()

	var files []*File

	packages := map[string]map[string]string{}

	for _, dir := range dirs {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			if entry.IsDir() {
				if entry.Name() == "testdata" || skipped(path, skip) {
					return filepath.SkipDir
				}

				return nil
			}

			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}

			set := token.NewFileSet()

			syntax, err := parser.ParseFile(set, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err //nolint:wrapcheck // It names the file.
			}

			name := syntax.Name.Name
			if packages[name] == nil {
				packages[name] = map[string]string{}
			}

			files = append(files, &File{Path: path, Syntax: syntax, Set: set, constants: packages[name], packages: packages})
			collectConstants(syntax, packages[name])

			return nil
		})
		if err != nil {
			tb.Fatal(err)
		}
	}

	return files
}

func skipped(path string, skip []string) bool {
	for _, suffix := range skip {
		if strings.HasSuffix(filepath.ToSlash(path), suffix) {
			return true
		}
	}

	return false
}

func collectConstants(file *ast.File, constants map[string]string) {
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok {
			return true
		}

		for i, name := range spec.Names {
			if i < len(spec.Values) {
				if text, ok := Literal(spec.Values[i]); ok {
					constants[name.Name] = text
				}
			}
		}

		return true
	})
}

// Literal is the text of a string literal.
func Literal(expr ast.Expr) (string, bool) {
	value, ok := expr.(*ast.BasicLit)
	if !ok || value.Kind != token.STRING {
		return "", false
	}

	text, err := strconv.Unquote(value.Value)

	return text, err == nil
}

// Text is the value of a string literal or constant, or false for anything the
// code only knows when it runs.
func (f *File) Text(expr ast.Expr) (string, bool) {
	switch value := expr.(type) {
	case *ast.Ident:
		text, ok := f.constants[value.Name]

		return text, ok
	case *ast.SelectorExpr:
		if name, ok := value.X.(*ast.Ident); ok {
			text, ok := f.packages[name.Name][value.Sel.Name]

			return text, ok
		}

		return "", false
	default:
		return Literal(expr)
	}
}

// Calls visits every call of the file with the name of what is called, and its
// qualifier: "decision" and "New" for decision.New(...).
func (f *File) Calls(visit func(call *ast.CallExpr, qualifier, name string)) {
	callsIn(f.Syntax, visit)
}

func callsIn(root ast.Node, visit func(call *ast.CallExpr, qualifier, name string)) {
	ast.Inspect(root, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}

		switch called := call.Fun.(type) {
		case *ast.Ident:
			visit(call, "", called.Name)
		case *ast.SelectorExpr:
			qualifier := ""
			if name, ok := called.X.(*ast.Ident); ok {
				qualifier = name.Name
			}

			visit(call, qualifier, called.Sel.Name)
		}

		return true
	})
}

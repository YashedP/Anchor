package guidetest

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
)

// requestLineMessage is the message of the line one request gets.
const requestLineMessage = "http request"

// slogFields are on every line by log/slog itself.
func slogFields() []string { return []string{"time", "level", "msg"} }

// lineScan finds the fields of the request line: the keys that reach the call
// that writes it, and nothing else its functions mention.
type lineScan struct {
	files  []*File
	fields map[string]bool
	// followed are the functions and variables already read, so that
	// "attrs = append(attrs, ...)" ends.
	followed map[string]bool
}

// requestLine takes the keys passed to the call in file that writes the request
// line, followed through variables, append, and the functions that return them,
// such as decision's LogAttrs. It reports whether there is such a call.
func requestLine(files []*File, path string, fields map[string]bool) bool {
	scan := &lineScan{files: files, fields: fields, followed: map[string]bool{}}
	written := false

	for _, file := range files {
		for _, function := range file.functions() {
			scan.everyLine(file, function)

			if filepath.Clean(file.Path) != filepath.Clean(path) {
				continue
			}

			callsIn(function, func(call *ast.CallExpr, _, _ string) {
				at := slices.IndexFunc(call.Args, func(argument ast.Expr) bool {
					text, ok := file.Text(argument)

					return ok && text == requestLineMessage
				})
				if at >= 0 {
					written = true

					scan.list(file, function, call.Args[at+1:], call.Ellipsis.IsValid())
				}
			})
		}
	}

	return written
}

// everyLine takes what a log handler adds to all lines: the keys of the slog
// attributes in a function that calls AddAttrs or WithAttrs.
func (s *lineScan) everyLine(file *File, function *ast.FuncDecl) {
	var (
		keys []string
		adds bool
	)

	callsIn(function, func(call *ast.CallExpr, qualifier, name string) {
		adds = adds || name == "AddAttrs" || name == "WithAttrs"

		if qualifier == "slog" && len(call.Args) > 1 {
			keys = append(keys, file.texts(function, call.Args[0])...)
		}
	})

	if adds {
		s.take(keys)
	}
}

func (s *lineScan) take(keys []string) {
	for _, key := range keys {
		s.fields[key] = true
	}
}

// list reads arguments as log/slog does: a key with the value after it, or one
// attribute. spread says that the last one is a slice of them.
func (s *lineScan) list(file *File, function *ast.FuncDecl, arguments []ast.Expr, spread bool) {
	for i := 0; i < len(arguments); i++ {
		if spread && i == len(arguments)-1 {
			s.slice(file, function, arguments[i])

			return
		}

		if keys := file.texts(function, arguments[i]); len(keys) > 0 {
			s.take(keys)

			i++ // Its value.

			continue
		}

		// One attribute, from slog or from a function of the app's own whose first
		// argument is the key.
		if call, ok := arguments[i].(*ast.CallExpr); ok && len(call.Args) > 0 {
			s.take(file.texts(function, call.Args[0]))
		}
	}
}

// slice reads an expression that is a slice of keys, values and attributes.
func (s *lineScan) slice(file *File, function *ast.FuncDecl, expr ast.Expr) {
	switch value := expr.(type) {
	case *ast.CompositeLit:
		s.list(file, function, value.Elts, false)
	case *ast.Ident:
		s.variable(file, function, value.Name)
	case *ast.CallExpr:
		if name, ok := value.Fun.(*ast.Ident); ok && name.Name == "append" && len(value.Args) > 0 {
			s.slice(file, function, value.Args[0])
			s.list(file, function, value.Args[1:], value.Ellipsis.IsValid())

			return
		}

		s.returned(file, value)
	}
}

// variable reads everything the function assigns to a variable.
func (s *lineScan) variable(file *File, function *ast.FuncDecl, name string) {
	if s.seen(file, function, name) {
		return
	}

	ast.Inspect(function, func(node ast.Node) bool {
		if assigned, ok := node.(*ast.AssignStmt); ok && len(assigned.Lhs) == len(assigned.Rhs) {
			for i, target := range assigned.Lhs {
				if variable, ok := target.(*ast.Ident); ok && variable.Name == name {
					s.slice(file, function, assigned.Rhs[i])
				}
			}
		}

		return true
	})
}

// returned reads what the called function returns: one of the same package, or a
// method of any.
func (s *lineScan) returned(file *File, call *ast.CallExpr) {
	name, anyPackage := typeName(call.Fun), false
	if _, ok := call.Fun.(*ast.SelectorExpr); ok {
		anyPackage = true
	}

	for _, other := range s.files {
		if !anyPackage && filepath.Dir(other.Path) != filepath.Dir(file.Path) {
			continue
		}

		for _, function := range other.functions() {
			if function.Name.Name != name || s.seen(other, function, "") {
				continue
			}

			ast.Inspect(function, func(node ast.Node) bool {
				if result, ok := node.(*ast.ReturnStmt); ok && len(result.Results) == 1 {
					s.slice(other, function, result.Results[0])
				}

				return true
			})
		}
	}
}

func (s *lineScan) seen(file *File, function *ast.FuncDecl, variable string) bool {
	key := file.Set.Position(function.Pos()).String() + " " + variable
	seen := s.followed[key]
	s.followed[key] = true

	return seen
}

func (f *File) functions() []*ast.FuncDecl {
	var functions []*ast.FuncDecl

	for _, declaration := range f.Syntax.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Body != nil {
			functions = append(functions, function)
		}
	}

	return functions
}

// texts is Text, and for a field of a range variable the values it takes: "a" and
// "b" for field.key in
//
//	for _, field := range []struct{ key, value string }{{"a", x}, {"b", y}} {
func (f *File) texts(function *ast.FuncDecl, expr ast.Expr) []string {
	if text, ok := f.Text(expr); ok {
		return []string{text}
	}

	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return nil
	}

	variable, ok := selector.X.(*ast.Ident)
	if !ok {
		return nil
	}

	var texts []string

	ast.Inspect(function, func(node ast.Node) bool {
		loop, ok := node.(*ast.RangeStmt)
		if !ok {
			return true
		}

		if value, ok := loop.Value.(*ast.Ident); ok && value.Name == variable.Name && within(loop, expr) {
			if rows, ok := loop.X.(*ast.CompositeLit); ok {
				texts = append(texts, f.column(rows, selector.Sel.Name)...)
			}
		}

		return true
	})

	return texts
}

func within(outer, inner ast.Node) bool {
	return outer.Pos() <= inner.Pos() && inner.End() <= outer.End() && outer.Pos() != token.NoPos
}

// column are the texts of one field in a list of structs written out.
func (f *File) column(rows *ast.CompositeLit, field string) []string {
	list, ok := rows.Type.(*ast.ArrayType)
	if !ok {
		return nil
	}

	structure, ok := list.Elt.(*ast.StructType)
	if !ok {
		return nil
	}

	var names []string

	for _, declared := range structure.Fields.List {
		for _, name := range declared.Names {
			names = append(names, name.Name)
		}
	}

	var texts []string

	for _, element := range rows.Elts {
		row, ok := element.(*ast.CompositeLit)
		if !ok {
			continue
		}

		for i, value := range row.Elts {
			name := ""
			if i < len(names) {
				name = names[i]
			}

			if named, ok := value.(*ast.KeyValueExpr); ok {
				name, value = typeName(named.Key), named.Value
			}

			if text, ok := f.Text(value); ok && name == field {
				texts = append(texts, text)
			}
		}
	}

	return texts
}

package consumeriface

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const ignoreDirective = "consumeriface:ignore"

//nolint:gochecknoglobals // Analyzer is the standard package-level export shape for go/analysis tools.
var Analyzer = &analysis.Analyzer{
	Name:       "consumeriface",
	Doc:        "reports consumer-owned interface methods that are never selected by the owning package",
	Run:        run,
	ResultType: reflect.TypeOf(struct{}{}),
}

type interfaceMethod struct {
	ifaceName string
	method    *types.Func
	pos       token.Pos
}

func run(pass *analysis.Pass) (any, error) {
	interfaces := collectInterfaces(pass)
	if len(interfaces) == 0 {
		return struct{}{}, nil
	}

	usedMethods := collectUsedInterfaceMethods(pass)
	for _, method := range interfaces {
		if usedMethods[method.method] {
			continue
		}

		pass.Reportf(method.pos, "%s.%s is declared but not used by this package", method.ifaceName, method.method.Name())
	}

	return struct{}{}, nil
}

func collectInterfaces(pass *analysis.Pass) []interfaceMethod {
	var interfaces []interfaceMethod

	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			genDecl, ok := decl.(*ast.GenDecl)
			if !ok || genDecl.Tok != token.TYPE {
				continue
			}

			interfaces = append(interfaces, collectInterfacesFromDecl(pass, genDecl)...)
		}
	}

	return interfaces
}

func collectInterfacesFromDecl(pass *analysis.Pass, genDecl *ast.GenDecl) []interfaceMethod {
	var interfaces []interfaceMethod

	for _, spec := range genDecl.Specs {
		typeSpec, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}

		if _, ok := typeSpec.Type.(*ast.InterfaceType); !ok {
			continue
		}

		interfaces = append(interfaces, collectMethodsFromTypeSpec(pass, genDecl, typeSpec)...)
	}

	return interfaces
}

func collectMethodsFromTypeSpec(pass *analysis.Pass, genDecl *ast.GenDecl, typeSpec *ast.TypeSpec) []interfaceMethod {
	typeObject, ok := pass.TypesInfo.Defs[typeSpec.Name].(*types.TypeName)
	if !ok {
		return nil
	}

	iface, ok := typeObject.Type().Underlying().(*types.Interface)
	if !ok {
		return nil
	}

	if shouldSkipInterface(genDecl, typeSpec, iface) {
		return nil
	}

	methods := make([]interfaceMethod, 0, iface.NumExplicitMethods())
	for method := range iface.ExplicitMethods() {
		methods = append(methods, interfaceMethod{
			ifaceName: typeSpec.Name.Name,
			method:    method,
			pos:       method.Pos(),
		})
	}

	return methods
}

func collectUsedInterfaceMethods(pass *analysis.Pass) map[*types.Func]bool {
	usedMethods := map[*types.Func]bool{}

	for _, file := range pass.Files {
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}

			selection := pass.TypesInfo.Selections[selector]
			if selection == nil {
				return true
			}

			if selection.Kind() != types.MethodVal && selection.Kind() != types.MethodExpr {
				return true
			}

			if !isInterfaceType(selection.Recv()) {
				return true
			}

			method, ok := selection.Obj().(*types.Func)
			if !ok {
				return true
			}

			usedMethods[method.Origin()] = true

			return true
		})
	}

	return usedMethods
}

func shouldSkipInterface(genDecl *ast.GenDecl, typeSpec *ast.TypeSpec, iface *types.Interface) bool {
	if hasIgnoreDirective(typeSpec.Doc) {
		return true
	}

	if len(genDecl.Specs) == 1 && hasIgnoreDirective(genDecl.Doc) {
		return true
	}

	return !iface.IsMethodSet()
}

func hasIgnoreDirective(comments *ast.CommentGroup) bool {
	if comments == nil {
		return false
	}

	for _, comment := range comments.List {
		text := strings.TrimSpace(comment.Text)
		text = strings.TrimSpace(strings.TrimPrefix(text, "//"))

		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/"))
		if text == ignoreDirective {
			return true
		}
	}

	return false
}

func isInterfaceType(typ types.Type) bool {
	if typ == nil {
		return false
	}

	if _, ok := typ.Underlying().(*types.Interface); ok {
		return true
	}

	return false
}

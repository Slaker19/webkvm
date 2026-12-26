package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Some commands of the CLI called routes that never existed.
func TestCLICallsRoutesThatExist(t *testing.T) {
	var routes [][]string // method, segments of the path
	for route := range realRouterRoutes(t) {
		method, path, _ := strings.Cut(route, " ")
		routes = append(routes, append([]string{method}, strings.Split(strings.Trim(path, "/"), "/")...))
	}
	files, err := filepath.Glob("../../cmd/cli/*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		source, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(source, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			f, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			method := map[string]string{"get": "GET", "post": "POST", "put": "PUT", "del": "DELETE", "upload": "POST"}[f.Sel.Name]
			path, _, _ := strings.Cut(cliPath(call.Args[0]), "?")
			if method == "" || !strings.HasPrefix(path, "/api/") {
				return true
			}
			calls++
			want := append([]string{method}, strings.Split(strings.Trim(path, "/"), "/")...)
			if !slices.ContainsFunc(routes, func(route []string) bool {
				return slices.EqualFunc(route, want, func(have, asked string) bool {
					return have == asked || strings.Contains(asked, "*") || strings.HasPrefix(have, "{")
				})
			}) {
				t.Errorf("%s: no route for %s %s", fset.Position(call.Pos()), method, path)
			}
			return true
		})
	}
	if calls < 50 {
		t.Errorf("only %d calls found", calls)
	}
}

// cliPath joins the pieces of a path, with an asterisk for those only known at
// run time.
func cliPath(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.BasicLit:
		if s, err := strconv.Unquote(e.Value); err == nil {
			return s
		}
	case *ast.BinaryExpr:
		return cliPath(e.X) + cliPath(e.Y)
	}
	return "*"
}

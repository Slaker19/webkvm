package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strings"
	"testing"
)

// guardNames are the middleware/handler helpers that actually gate a
// route on role or capability. SessionEnforcer and friends authenticate
// but do not authorize, so they must not count as a guard.
var guardNames = map[string]bool{
	"RequireRole":         true,
	"RequireAtLeast":      true,
	"requireVMOwnership":  true,
	"requireCapability":   true,
	"requirePermission":   true,
	"requireVolumeAccess": true,
}

func isGuardExpr(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && guardNames[sel.Sel.Name] {
			found = true
			return false
		}
		return true
	})
	return found
}

func anyGuard(args []ast.Expr) bool {
	for _, a := range args {
		if isGuardExpr(a) {
			return true
		}
	}
	return false
}

func isMutatingMethod(name string) bool {
	switch name {
	case "Post", "Put", "Patch", "Delete":
		return true
	}
	return false
}

func firstStringLit(args []ast.Expr) string {
	if len(args) == 0 {
		return "?"
	}
	if lit, ok := args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
		return strings.Trim(lit.Value, "`\"")
	}
	return "?"
}

type routeScope struct {
	guarded bool
	prefix  string
}

func walkRouterBody(body *ast.BlockStmt, scope routeScope, offenders *[]string) {
	for _, st := range body.List {
		walkRouterStmt(st, &scope, offenders)
	}
}

func walkRouterStmt(st ast.Stmt, scope *routeScope, offenders *[]string) {
	switch s := st.(type) {
	case *ast.BlockStmt:
		for _, inner := range s.List {
			walkRouterStmt(inner, scope, offenders)
		}
	case *ast.IfStmt:
		for _, inner := range s.Body.List {
			walkRouterStmt(inner, scope, offenders)
		}
		if s.Else != nil {
			walkRouterStmt(s.Else, scope, offenders)
		}
	case *ast.ForStmt:
		for _, inner := range s.Body.List {
			walkRouterStmt(inner, scope, offenders)
		}
	case *ast.RangeStmt:
		for _, inner := range s.Body.List {
			walkRouterStmt(inner, scope, offenders)
		}
	case *ast.ExprStmt:
		walkRouterCall(s.X, scope, offenders)
	case *ast.GoStmt:
		walkRouterCall(s.Call, scope, offenders)
	case *ast.DeferStmt:
		walkRouterCall(s.Call, scope, offenders)
	case *ast.AssignStmt:
		for _, rhs := range s.Rhs {
			ast.Inspect(rhs, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "r" && (sel.Sel.Name == "Group" || sel.Sel.Name == "Route") {
					walkRouterCall(call, scope, offenders)
					*offenders = append(*offenders, sel.Sel.Name+" "+scope.prefix+"assigned to a variable: register the routes inline so this test can see them")
					return false
				}
				return true
			})
		}
	}
}

func walkRouterCall(e ast.Expr, scope *routeScope, offenders *[]string) {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	recv, isIdent := sel.X.(*ast.Ident)

	// Inline form: r.With(auth.RequireRole(...)).Delete(...)
	if !isIdent {
		if inner, ok := sel.X.(*ast.CallExpr); ok {
			if isel, ok := inner.Fun.(*ast.SelectorExpr); ok && isel.Sel.Name == "With" {
				if id, ok := isel.X.(*ast.Ident); ok && id.Name == "r" &&
					isMutatingMethod(sel.Sel.Name) && !anyGuard(inner.Args) && !scope.guarded {
					*offenders = append(*offenders, sel.Sel.Name+" "+scope.prefix+firstStringLit(call.Args))
				}
			}
		}
		return
	}
	if recv.Name != "r" {
		return
	}

	switch sel.Sel.Name {
	case "Use":
		if anyGuard(call.Args) {
			scope.guarded = true
		}
	case "Group":
		for _, a := range call.Args {
			if fl, ok := a.(*ast.FuncLit); ok {
				walkRouterBody(fl.Body, *scope, offenders)
			}
		}
	case "Route":
		child := *scope
		child.prefix += firstStringLit(call.Args)
		for _, a := range call.Args {
			if fl, ok := a.(*ast.FuncLit); ok {
				walkRouterBody(fl.Body, child, offenders)
			}
		}
	case "Post", "Put", "Patch", "Delete":
		if !scope.guarded {
			*offenders = append(*offenders, sel.Sel.Name+" "+scope.prefix+firstStringLit(call.Args))
		}
	}
}

// allowedUnguarded lists mutating routes that intentionally have no
// role/capability gate in router.go, with the reason. Adding an entry is
// a deliberate act; a new route must either sit under a guard or be
// justified here.
var allowedUnguarded = map[string]string{
	"Post /api/alerts/webhook":             "public Alertmanager webhook; authenticated by its own shared secret",
	"Post /api/events/ticket":              "mints a short-lived SSE ticket for any authenticated session",
	"Post /api/auth/login":                 "public login",
	"Post /api/auth/login/2fa":             "public second factor step",
	"Post /api/auth/webauthn/login/begin":  "public discoverable passkey ceremony",
	"Post /api/auth/webauthn/login/finish": "public discoverable passkey ceremony",
	"Post /api/auth/logout":                "any authenticated session may log itself out",
	"Post /api/auth/refresh":               "any authenticated session may refresh itself",
	"Post /api/auth/2fa/setup":             "self-service TOTP enrollment for the calling account",
	"Post /api/auth/2fa/enable":            "self-service TOTP enrollment for the calling account",
	"Post /api/auth/2fa/disable":           "self-service TOTP enrollment for the calling account",
	"Post /api/push/subscribe":             "self-service Web Push subscription for the calling account",
	"Delete /api/push/subscribe":           "self-service Web Push subscription for the calling account",
	"Post /api/push/test":                  "self-service Web Push test notification to the calling account",
	"Post /api/tokens/":                    "self-service API token mint; the store scopes it to the caller",
	"Post /api/tokens/{id}/revoke":         "self-service API token revoke; the store scopes it to the caller",
	"Delete /api/tokens/{id}":              "self-service API token delete; the store scopes it to the caller",
	"Put /api/users/me/password":           "self-service password change for the calling account",
}

// TestMutatingRoutesAreGuarded is the regression guard for the class of
// bug where a mutating route is registered on a router with no role or
// capability gate: /api/backup/jobs once sat at the top level and any
// viewer could read the whole fleet's jobs. It parses router.go and
// requires every Post/Put/Patch/Delete to sit inside a Group/Route whose
// body applies a guard, or behind an inline r.With(guard).
//
// Routes registered inside mounted helpers (mountVMRoutes and friends)
// are out of scope: they are guarded by the caller that mounts them.
func TestMutatingRoutesAreGuarded(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "router.go", nil, 0)
	if err != nil {
		t.Fatalf("parse router.go: %v", err)
	}
	var offenders []string
	ast.Inspect(file, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "NewRouter" {
			return true
		}
		walkRouterBody(fn.Body, routeScope{}, &offenders)
		return false
	})
	if len(offenders) == 0 {
		t.Fatal("no mutating routes found: the parser stopped matching router.go, so this test would pass vacuously")
	}
	sort.Strings(offenders)
	for _, o := range offenders {
		if _, ok := allowedUnguarded[o]; ok {
			continue
		}
		t.Errorf("mutating route %q has no role/capability guard in router.go; put it under r.Use(auth.RequireAtLeast(...)) / RequireRole / requireVMOwnership, or justify it in allowedUnguarded", o)
	}
}

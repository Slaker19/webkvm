package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"webkvm/internal/auth"
	"webkvm/internal/config"
	"webkvm/internal/models"
	"webkvm/internal/tokens"
	"webkvm/internal/user"
)

// CreateToken rejects a scope that nothing enforces.
func TestCreateToken_RejectsUnknownScopes(t *testing.T) {
	dir := t.TempDir()
	store, err := tokens.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{tokens: store}

	// Token con scopes no soportados -> debe dar 400 Bad Request
	body, _ := json.Marshal(map[string]any{
		"name":   "ci-token",
		"scopes": []string{"vms:read"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/tokens", bytes.NewReader(body))
	req.Header.Set("X-User", "alice")
	req.Header.Set("X-Role", models.RoleOperator)
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	h.CreateToken(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("se esperaba 400 Bad Request al solicitar scopes granulares; got %d: %s", rec.Code, rec.Body.String())
	}

	// Token sin scopes -> permitido (201 Created)
	bodyOk, _ := json.Marshal(map[string]any{
		"name": "valid-token",
	})
	reqOk := httptest.NewRequest(http.MethodPost, "/api/tokens", bytes.NewReader(bodyOk))
	reqOk.Header.Set("X-User", "alice")
	reqOk.Header.Set("X-Role", models.RoleOperator)
	reqOk.Header.Set("Content-Type", "application/json")

	recOk := httptest.NewRecorder()
	h.CreateToken(recOk, reqOk)

	if recOk.Code != http.StatusCreated {
		t.Fatalf("se esperaba 201 Created sin scopes; got %d: %s", recOk.Code, recOk.Body.String())
	}
}

// A limited token must never reach a console, a credential, another account or
// the settings, whatever routes are added later; and every rule must name a
// route that exists, or the scope silently lacks it.
func TestTokenScopesAgainstTheRealRouter(t *testing.T) {
	forbidden := regexp.MustCompile(`/(console|vnc|spice|spice-ws|serial|rdp|graphics|clipboard|terminal|terminal-ticket|console-ticket|vnc-ticket|` +
		`exec|reset-password|export|import|import-ova|provision|cloudinit|tokens|users|settings|audit|notify|push|system|pve|snippets|` +
		`restore|restore-as-vm|browse|files/\{filename\}|usb|pci|shared-folders|make-template|ssh|install-script|ticket)(/|$)`)
	routes := realRouterRoutes(t)
	param := regexp.MustCompile(`\{[^}]+\}`)
	for _, scope := range tokens.Scopes() {
		tok := tokens.Token{Scopes: []string{scope}}
		allowed := 0
		for route := range routes {
			method, path, _ := strings.Cut(route, " ")
			if !tok.Allows(method, param.ReplaceAllString(path, "x")) {
				continue
			}
			allowed++
			if forbidden.MatchString(path) {
				t.Errorf("scope %s allows %s", scope, route)
			}
			if (scope == tokens.ScopeRead || scope == tokens.ScopeMetrics) && method != http.MethodGet {
				t.Errorf("scope %s allows %s", scope, route)
			}
			if scope == tokens.ScopeBackup && method == http.MethodDelete {
				t.Errorf("scope %s allows %s", scope, route)
			}
		}
		if allowed == 0 {
			t.Errorf("scope %s allows nothing", scope)
		}
		for _, rule := range tokens.Rules(scope) {
			pattern := regexp.QuoteMeta(rule)
			pattern = strings.ReplaceAll(pattern, `/\*\*`, `(/.*)?`)
			pattern = strings.ReplaceAll(pattern, `\*`, `(\{[^}]+\})`)
			re := regexp.MustCompile("^" + pattern + "$")
			found := false
			for route := range routes {
				if re.MatchString(route) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("scope %s: no route for %q", scope, rule)
			}
		}
	}
}

// C-01: /api/tokens requires at least operator role; viewers get 403 on GET and POST.
func TestTokensRBAC_ViewerForbiddenOperatorAllowed(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")

	us, err := user.NewStore(dir)
	if err != nil {
		t.Fatalf("user store: %v", err)
	}
	for _, u := range []struct{ name, role string }{
		{"viewuser", models.RoleViewer},
		{"opuser", models.RoleOperator},
	} {
		if _, err := us.Create(models.CreateUserRequest{
			Username: u.name,
			Password: "Str0ng-Pass#2026",
			Role:     u.role,
		}); err != nil {
			t.Fatalf("create %s: %v", u.name, err)
		}
	}

	tokStore, err := tokens.New(dir)
	if err != nil {
		t.Fatalf("tokens store: %v", err)
	}
	authMgr := auth.NewManager("tokens-rbac-test-secret", nil)
	t.Cleanup(authMgr.Close)

	viewerJWT, _, err := authMgr.GenerateToken("viewuser", models.RoleViewer)
	if err != nil {
		t.Fatalf("viewer jwt: %v", err)
	}
	operatorJWT, _, err := authMgr.GenerateToken("opuser", models.RoleOperator)
	if err != nil {
		t.Fatalf("operator jwt: %v", err)
	}

	r := NewRouter(
		&config.Config{DataDir: dir},
		nil, nil, authMgr, nil, nil, nil, us, nil,
		nil, nil, nil, nil, tokStore, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil,
	)

	cases := []struct {
		name, method, jwt, body string
		want                    int
	}{
		{"viewer GET /api/tokens -> 403", http.MethodGet, viewerJWT, "", http.StatusForbidden},
		{"viewer POST /api/tokens -> 403", http.MethodPost, viewerJWT, `{"name":"v-tok"}`, http.StatusForbidden},
		{"operator GET /api/tokens -> 200", http.MethodGet, operatorJWT, "", http.StatusOK},
		{"operator POST /api/tokens -> 201", http.MethodPost, operatorJWT, `{"name":"op-tok"}`, http.StatusCreated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/api/tokens", bytes.NewBufferString(tc.body))
			req.Header.Set("Authorization", "Bearer "+tc.jwt)
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("%s: got %d, want %d (%s)", tc.name, rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

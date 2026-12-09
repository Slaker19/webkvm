package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"webkvm/internal/audit"
	"webkvm/internal/auth"
	"webkvm/internal/user"
)

func TestSessionRevocationPersistence(t *testing.T) {
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	dir := t.TempDir()
	users, err := user.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := users.Get("admin")
	if err != nil {
		t.Fatal(err)
	}
	aud, err := audit.New(filepath.Join(dir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = aud.Close() })

	for _, action := range []string{"logout", "refresh"} {
		t.Run(action, func(t *testing.T) {
			const secret = "test-secret-revocation"
			path := filepath.Join(t.TempDir(), "revoked.json")
			mgr := auth.NewManagerWithPath(secret, nil, path)
			t.Cleanup(mgr.Close)
			h := &Handler{auth: mgr, userStore: users, audit: aud}
			endpoint := h.Logout
			if action == "refresh" {
				endpoint = h.Refresh
			}
			call := func(token string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/api/auth/"+action, nil)
				req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
				req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: "test-csrf"})
				req.Header.Set("X-CSRF-Token", "test-csrf")
				res := httptest.NewRecorder()
				mgr.Middleware(http.HandlerFunc(endpoint)).ServeHTTP(res, req)
				return res
			}
			issue := func() string {
				t.Helper()
				token, _, err := mgr.GenerateTokenWithMustChange(admin.Username, admin.Role, false, admin.SessionEpoch)
				if err != nil {
					t.Fatal(err)
				}
				return token
			}

			old := issue()
			res := call(old)
			if res.Code != http.StatusOK {
				t.Fatalf("healthy store: status = %d, want 200", res.Code)
			}
			if action == "refresh" {
				var fresh string
				for _, c := range res.Result().Cookies() {
					if c.Name == auth.SessionCookieName {
						fresh = c.Value
					}
				}
				if _, err := mgr.ValidateToken(fresh); err != nil || fresh == old {
					t.Fatalf("refresh did not issue a valid replacement: %v", err)
				}
			}

			// A directory in place of the temporary file forces a write
			// failure even when the tests run as root.
			if err := os.Mkdir(path+".tmp", 0700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Remove(path + ".tmp") })
			pending := issue()
			res = call(pending)
			if res.Code != http.StatusInternalServerError {
				t.Fatalf("failed write: status = %d, want 500", res.Code)
			}
			cookies := res.Result().Cookies()
			if action == "refresh" && len(cookies) != 0 {
				t.Fatal("failed refresh returned cookies")
			}
			if action == "logout" {
				if len(cookies) != 2 {
					t.Fatal("failed logout did not clear both cookies")
				}
				for _, c := range cookies {
					if c.Value != "" || c.MaxAge >= 0 {
						t.Fatal("failed logout returned a live cookie")
					}
				}
			}
			if _, err := mgr.ValidateToken(pending); err == nil {
				t.Fatal("write failure left the session valid in memory")
			}

			reloaded := auth.NewManagerWithPath(secret, nil, path)
			t.Cleanup(reloaded.Close)
			if _, err := reloaded.ValidateToken(old); err == nil {
				t.Fatal("reloading after a failed write lost an acknowledged revocation")
			}

			if err := os.Remove(path + ".tmp"); err != nil {
				t.Fatal(err)
			}
			if res := call(issue()); res.Code != http.StatusOK {
				t.Fatalf("recovered store: status = %d, want 200", res.Code)
			}
			recovered := auth.NewManagerWithPath(secret, nil, path)
			t.Cleanup(recovered.Close)
			if _, err := recovered.ValidateToken(pending); err == nil {
				t.Fatal("successful save did not persist the pending revocation")
			}
		})
	}
}

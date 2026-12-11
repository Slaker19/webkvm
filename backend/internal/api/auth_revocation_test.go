package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webkvm/internal/audit"
	"webkvm/internal/auth"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

func TestSessionRevocationPersistence(t *testing.T) {
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	dir := t.TempDir()
	users, err := user.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := users.Create(models.CreateUserRequest{
		Username: "rev2", Password: "Str0ng-Pass#2026", Role: models.RoleAdmin,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := users.Create(models.CreateUserRequest{
		Username: "rev3", Password: "Str0ng-Pass#2026", Role: models.RoleAdmin,
	}); err != nil {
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
			// The refresh limiter is per username: each phase signs a
			// different account so the limiter does not mask the write error.
			issue := func(username string) string {
				t.Helper()
				token, _, err := mgr.GenerateTokenWithMustChange(username, models.RoleAdmin, false, 0)
				if err != nil {
					t.Fatal(err)
				}
				return token
			}

			old := issue("admin")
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

			// Block the temporary record of the pending revocation so its
			// save fails even as root, without disturbing the healthy record.
			pending := issue("rev2")
			jti := jtiOf(t, pending)
			sum := sha256.Sum256([]byte(jti))
			blocked := filepath.Join(path+".d", hex.EncodeToString(sum[:])+".json.tmp")
			if err := os.MkdirAll(filepath.Dir(blocked), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(blocked, 0700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(blocked) })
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

			if err := os.RemoveAll(blocked); err != nil {
				t.Fatal(err)
			}
			if res := call(issue("rev3")); res.Code != http.StatusOK {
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

func jtiOf(t *testing.T, token string) string {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("malformed token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		JTI string `json:"jti"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.JTI == "" {
		t.Fatal("token has no jti")
	}
	return claims.JTI
}

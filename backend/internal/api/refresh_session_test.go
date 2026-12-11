package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"webkvm/internal/auth"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

func TestRefreshLimitsAccountAndPreservesCurrentSession(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	users, err := user.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager := auth.NewManagerWithPath("test-secret", nil, filepath.Join(dir, "revoked.json"))
	t.Cleanup(manager.Close)
	h := &Handler{auth: manager, userStore: users}

	mint := func(name string) string {
		t.Helper()
		u, err := users.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		token, _, err := manager.GenerateTokenWithMustChange(name, u.Role, u.MustChangePassword, u.SessionEpoch)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	refresh := func(token, ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
		req.RemoteAddr = ip
		req.Header.Set("Authorization", "Bearer "+token)
		rw := httptest.NewRecorder()
		manager.Middleware(http.HandlerFunc(h.Refresh)).ServeHTTP(rw, req)
		return rw
	}
	for _, name := range []string{"viewer1", "viewer2"} {
		if _, err := users.Create(models.CreateUserRequest{Username: name, Password: "Str0ng-Pass#2026", Role: models.RoleViewer}); err != nil {
			t.Fatal(err)
		}
	}

	first, another := mint("viewer1"), mint("viewer1")
	rw := refresh(first, "192.0.2.1:1234")
	if rw.Code != http.StatusOK {
		t.Fatalf("first refresh: %d %s", rw.Code, rw.Body)
	}
	if _, err := manager.ValidateToken(first); err == nil {
		t.Fatal("rotated token still valid")
	}

	rw = refresh(another, "192.0.2.2:1234")
	if rw.Code != http.StatusTooManyRequests || len(rw.Result().Cookies()) != 0 {
		t.Fatalf("limited refresh set cookies or returned the wrong status: %d %v", rw.Code, rw.Header())
	}
	if retry, err := strconv.Atoi(rw.Header().Get("Retry-After")); err != nil || retry < 1 || retry > 60 {
		t.Fatalf("invalid Retry-After: %q", rw.Header().Get("Retry-After"))
	}
	if _, err := manager.ValidateToken(another); err != nil {
		t.Fatalf("limited refresh revoked the current token: %v", err)
	}
	if rw := refresh(mint("viewer2"), "192.0.2.2:1234"); rw.Code != http.StatusOK {
		t.Fatalf("another account was limited: %d %s", rw.Code, rw.Body)
	}
}

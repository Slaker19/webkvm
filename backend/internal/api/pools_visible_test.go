package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"webkvm/internal/models"
	"webkvm/internal/user"
)

func TestPoolVisibleTo(t *testing.T) {
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	us, err := user.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("user store: %v", err)
	}

	if _, err := us.Create(models.CreateUserRequest{
		Username: "op-allowed",
		Password: "Str0ng-Pass#2026",
		Role:     models.RoleOperator,
	}); err != nil {
		t.Fatalf("create op-allowed: %v", err)
	}
	allowed := []string{"pool-a"}
	if _, err := us.Update("op-allowed", models.UpdateUserRequest{AllowedPools: &allowed}); err != nil {
		t.Fatalf("update op-allowed: %v", err)
	}

	if _, err := us.Create(models.CreateUserRequest{
		Username: "op-denied",
		Password: "Str0ng-Pass#2026",
		Role:     models.RoleOperator,
	}); err != nil {
		t.Fatalf("create op-denied: %v", err)
	}
	other := []string{"pool-b"}
	if _, err := us.Update("op-denied", models.UpdateUserRequest{AllowedPools: &other}); err != nil {
		t.Fatalf("update op-denied: %v", err)
	}

	if _, err := us.Create(models.CreateUserRequest{
		Username: "op-inactive",
		Password: "Str0ng-Pass#2026",
		Role:     models.RoleOperator,
	}); err != nil {
		t.Fatalf("create op-inactive: %v", err)
	}
	inactive := false
	if _, err := us.Update("op-inactive", models.UpdateUserRequest{Active: &inactive}); err != nil {
		t.Fatalf("deactivate op-inactive: %v", err)
	}

	reqFor := func(username, role string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/storage/pools", nil)
		if username != "" {
			req.Header.Set("X-User", username)
		}
		if role != "" {
			req.Header.Set("X-Role", role)
		}
		return req
	}

	h := &Handler{userStore: us}
	hNilStore := &Handler{}

	cases := []struct {
		name    string
		handler *Handler
		req     *http.Request
		pool    string
		want    bool
	}{
		{"empty user denied", h, reqFor("", models.RoleOperator), "pool-a", false},
		{"empty user with admin header denied", h, reqFor("", models.RoleAdmin), "pool-a", false},
		{"nil store denied", hNilStore, reqFor("admin", models.RoleAdmin), "pool-a", false},
		{"nonexistent user denied", h, reqFor("ghost", models.RoleAdmin), "pool-a", false},
		{"inactive user denied", h, reqFor("op-inactive", models.RoleOperator), "pool-a", false},
		{"admin allowed", h, reqFor("admin", models.RoleAdmin), "pool-a", true},
		{"operator with pool in AllowedPools allowed", h, reqFor("op-allowed", models.RoleOperator), "pool-a", true},
		{"operator without pool in AllowedPools denied", h, reqFor("op-denied", models.RoleOperator), "pool-a", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.handler.poolVisibleTo(tc.req, tc.pool); got != tc.want {
				t.Errorf("poolVisibleTo() = %v, want %v", got, tc.want)
			}
		})
	}
}

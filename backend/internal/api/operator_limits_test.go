package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/config"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

// Three ways an operator had of going past their permissions by editing.
func TestOperatorCannotEditPastTheirLimits(t *testing.T) {
	us, err := user.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.Create(models.CreateUserRequest{Username: "op", Password: "Str0ng-Pass#2026", Role: models.RoleOperator, AllowedNetworks: []string{"lab"}}); err != nil {
		t.Fatal(err)
	}
	be := &idmapFakeBackend{vm: models.VM{ID: "ct1", Name: "ct1", Type: "container", Hypervisor: "incus"}}
	h := &Handler{userStore: us, compute: be, cfg: &config.Config{IncusEnabled: true}}
	r := chi.NewRouter()
	r.Patch("/api/vms/{id}", h.UpdateVM)
	r.Post("/api/vms/{id}/proxies", h.CreateProxyDevice)
	send := func(method, path, body string) int {
		req := reqWithRole(method, path, []byte(body), models.RoleOperator)
		req.Header.Set("X-User", "op")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code
	}
	for body, want := range map[string]int{
		`{"raw_idmap":"both 0 0"}`: http.StatusForbidden,
		`{"network":"other"}`:      http.StatusForbidden,
		`{"network":"lab"}`:        http.StatusOK,
		`{"raw_idmap":""}`:         http.StatusOK,
		`{"vcpus":-1}`:             http.StatusBadRequest,
		`{"disk_gb":50}`:           http.StatusBadRequest,
	} {
		if got := send(http.MethodPatch, "/api/vms/ct1", body); got != want {
			t.Errorf("%s = %d, want %d", body, got, want)
		}
	}
	if got := send(http.MethodPost, "/api/vms/ct1/proxies", `{"name":"p","listen":"unix:/etc/x.sock","connect":"tcp:127.0.0.1:80"}`); got != http.StatusForbidden {
		t.Errorf("unix socket on the host = %d", got)
	}
	for _, u := range be.updated {
		if u.RawIDMap != nil && strings.Contains(*u.RawIDMap, "0") {
			t.Error("the map reached the backend")
		}
	}
}

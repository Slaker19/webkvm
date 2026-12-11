package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/auth"
	"webkvm/internal/config"
	"webkvm/internal/models"
)

func TestNetworkProfilesAPI(t *testing.T) {
	h := &Handler{cfg: &config.Config{DataDir: t.TempDir()}}
	r := chi.NewRouter()
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireRole(models.RoleAdmin))
		r.Get("/profiles", h.listNetworkProfiles)
		r.Post("/profiles", h.saveNetworkProfile)
		r.Put("/profiles/{name}", h.saveNetworkProfile)
		r.Delete("/profiles/{name}", h.deleteNetworkProfile)
	})
	call := func(method, path, body, role string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-User", "test")
		req.Header.Set("X-Role", role)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d: %s", method, path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	body := `{"name":"br0","bridge":"br0","vlan":20,"mtu":1500,"mode":"bridge"}`
	call("GET", "/profiles", "", "viewer", http.StatusForbidden)
	call("POST", "/profiles", body, "admin", http.StatusCreated)
	call("POST", "/profiles", body, "admin", http.StatusConflict)
	if got := call("GET", "/profiles", "", "admin", http.StatusOK); !strings.Contains(got, `"vlan":20`) {
		t.Fatalf("profile missing: %s", got)
	}
	call("PUT", "/profiles/other", body, "admin", http.StatusBadRequest)
	call("PUT", "/profiles/br0", strings.Replace(body, "1500", "100", 1), "admin", http.StatusBadRequest)
	call("PUT", "/profiles/br0", strings.Replace(body, "1500", "9000", 1), "admin", http.StatusOK)
	call("DELETE", "/profiles/br0", "", "admin", http.StatusNoContent)
	call("DELETE", "/profiles/br0", "", "admin", http.StatusNotFound)
}

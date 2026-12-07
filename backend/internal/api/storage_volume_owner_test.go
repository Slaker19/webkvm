package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"webkvm/internal/auth"
	"webkvm/internal/user"
	"webkvm/internal/volumes"

	"github.com/go-chi/chi/v5"
)

func TestVolumeOwnerAssignment(t *testing.T) {
	dir := t.TempDir()
	users, err := user.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	owners, err := volumes.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{userStore: users, volumeOwners: owners}
	r := chi.NewRouter()
	r.With(auth.RequireRole("admin")).Put("/api/storage/volumes/{pool}/{name}/owner", h.SetVolumeOwner)
	for _, tc := range []struct {
		role, path, body string
		status           int
	}{
		{"operator", "/api/storage/volumes/p/d/owner", `{"owner":"admin"}`, 403},
		{"admin", "/api/storage/volumes/p/d/owner", `{"owner":"nobody"}`, 400},
		{"admin", "/api/storage/volumes/p/a..b/owner", `{"owner":"admin"}`, 400},
		{"admin", "/api/storage/volumes/p/d/owner", `{"owner":"admin","groups":["dev"]}`, 200},
	} {
		req := httptest.NewRequest(http.MethodPut, tc.path, strings.NewReader(tc.body))
		req.Header.Set(auth.HeaderRole, tc.role)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("%s %s: %d %s", tc.role, tc.path, w.Code, w.Body.String())
		}
	}
	o, ok := owners.Get("p", "d")
	if !ok || o.Owner != "admin" || o.CreatedAt.IsZero() {
		t.Fatalf("owner: %+v", o)
	}
}

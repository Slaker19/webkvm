package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type snapshotConflictBackend struct{ compute.Backend }

func (snapshotConflictBackend) DeleteSnapshot(string, string) (int64, error) {
	return 0, compute.ErrSnapshotHasChildren
}

func TestDeleteSnapshotWithChildrenReturnsConflict(t *testing.T) {
	h := &Handler{compute: snapshotConflictBackend{}}
	req := httptest.NewRequest(http.MethodDelete, "/api/vms/vm/snapshots/old", nil)
	req.Header.Set("X-User", "admin")
	req.Header.Set("X-Role", models.RoleAdmin)
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("id", "vm")
	ctx.URLParams.Add("sid", "old")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx))
	rec := httptest.NewRecorder()
	h.DeleteSnapshot(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "delete the newest ones first") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

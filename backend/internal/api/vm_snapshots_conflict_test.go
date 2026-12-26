package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type snapshotConflictBackend struct {
	compute.Backend
	err error
}

func (b snapshotConflictBackend) DeleteSnapshot(string, string) (int64, error) {
	return 0, b.err
}

func TestDeleteSnapshotConflicts(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{compute.ErrSnapshotHasChildren, `"code":"snapshot_has_children"`},
		{fmt.Errorf("%w: base", compute.ErrSnapshotParentFirst), `delete that one first: base"`},
		{fmt.Errorf("%w: clone.qcow2", compute.ErrVolumeHasDependents), "other disks depend on this snapshot: clone.qcow2"},
	} {
		h := &Handler{compute: snapshotConflictBackend{err: tc.err}}
		req := httptest.NewRequest(http.MethodDelete, "/api/vms/vm/snapshots/old", nil)
		req.Header.Set("X-User", "admin")
		req.Header.Set("X-Role", models.RoleAdmin)
		ctx := chi.NewRouteContext()
		ctx.URLParams.Add("id", "vm")
		ctx.URLParams.Add("sid", "old")
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx))
		rec := httptest.NewRecorder()
		h.DeleteSnapshot(rec, req)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
}

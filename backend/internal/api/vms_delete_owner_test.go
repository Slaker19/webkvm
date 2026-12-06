package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/models"
)

type deleteOwnerBackend struct {
	*createContainerBackend
	owner   string
	deleted bool
}

func (b *deleteOwnerBackend) GetVMMeta(string) (models.VMMeta, error) {
	return models.VMMeta{OwnerID: b.owner}, nil
}

func (b *deleteOwnerBackend) DeleteDomain(string) error {
	b.deleted = true
	return nil
}

func TestDeleteVMRejectsNonOwnerEvenWithAccess(t *testing.T) {
	for _, owner := range []string{"alice", ""} {
		t.Run("owner="+owner, func(t *testing.T) {
			h, backend := newCreateContainerHarness(t, models.Quota{})
			fake := &deleteOwnerBackend{createContainerBackend: backend, owner: owner}
			h.compute = fake
			req := httptest.NewRequest(http.MethodDelete, "/api/vms/shared", nil)
			req.Header.Set("X-User", "carol")
			req.Header.Set("X-Role", models.RoleOperator)
			ctx := chi.NewRouteContext()
			ctx.URLParams.Add("id", "shared")
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx))
			rec := httptest.NewRecorder()
			h.DeleteVM(rec, req)
			if rec.Code != http.StatusForbidden || fake.deleted {
				t.Fatalf("status=%d deleted=%v body=%s", rec.Code, fake.deleted, rec.Body.String())
			}
		})
	}
}

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"webkvm/internal/models"
	"webkvm/internal/volumes"
)

type resizeACLBackend struct {
	*probeMockBackend
	err     error
	resized bool
}

func (b *resizeACLBackend) FindVolumeAttachments(pool, name string) ([]models.VolumeAttachment, error) {
	if b.err != nil {
		return nil, b.err
	}
	return b.probeMockBackend.FindVolumeAttachments(pool, name)
}
func (b *resizeACLBackend) GetStorageVolume(pool, name string) (models.StorageVolume, error) {
	return models.StorageVolume{Capacity: 20 << 30}, nil
}
func (b *resizeACLBackend) ResizeStorageVolume(pool, name string, capacity int64) error {
	b.resized = true
	return nil
}

// BackingDependents answers the guard that refuses to resize a base image
// some clone still backs onto.
func (b *resizeACLBackend) BackingDependents(pool, name string) ([]string, error) {
	return nil, nil
}

func TestResizeVolumeAttachmentAccess(t *testing.T) {
	h, _, _ := setupProbeTest(t)
	b := &resizeACLBackend{probeMockBackend: h.compute.(*probeMockBackend)}
	h.compute = b
	allowed := []string{"poolA", "poolB"}
	if _, err := h.userStore.Update("bob", models.UpdateUserRequest{AllowedPools: &allowed}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, user, role string
		lookupErr        error
		want             int
	}{
		{"other user", "bob", models.RoleOperator, nil, http.StatusForbidden},
		{"owner", "alice", models.RoleOperator, nil, http.StatusOK},
		{"admin", "admin", models.RoleAdmin, nil, http.StatusOK},
		{"lookup error", "alice", models.RoleOperator, errors.New("lookup failed"), http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b.err, b.resized = tc.lookupErr, false
			entries := map[string]volumes.Owner{}
			if tc.lookupErr == nil {
				entries["poolA/alice.qcow2"] = volumes.Owner{Owner: "alice", Groups: []string{"team"}, CreatedAt: time.Unix(12345, 0), Capacity: 20 << 30}
			}
			h.volumeOwners = volumeStore(t, entries)
			before, existed := h.volumeOwners.Get("poolA", "alice.qcow2")
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"capacity":10}`))
			req.Header.Set("X-User", tc.user)
			req.Header.Set("X-Role", tc.role)
			rc := chi.NewRouteContext()
			rc.URLParams.Add("pool", "poolA")
			rc.URLParams.Add("name", "alice.qcow2")
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rc))
			rec := httptest.NewRecorder()
			h.ResizeVolume(rec, req)
			if rec.Code != tc.want || b.resized != (tc.want == http.StatusOK) {
				t.Fatalf("status=%d resized=%v body=%s", rec.Code, b.resized, rec.Body.String())
			}
			after, ok := h.volumeOwners.Get("poolA", "alice.qcow2")
			wantCapacity := before.Capacity
			if tc.want == http.StatusOK {
				wantCapacity = 10 << 30
			}
			if ok != existed || after.Capacity != wantCapacity || after.Owner != before.Owner || !after.CreatedAt.Equal(before.CreatedAt) || strings.Join(after.Groups, ",") != strings.Join(before.Groups, ",") {
				t.Fatalf("ownership before=%+v/%v after=%+v/%v", before, existed, after, ok)
			}
		})
	}
}

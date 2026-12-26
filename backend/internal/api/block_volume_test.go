package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/volumes"

	"github.com/go-chi/chi/v5"
)

type lunBackend struct {
	*attachVolumeBackend
	luns map[string][]models.StorageVolume
}

func (b *lunBackend) ListStorageVolumes(pool string) ([]models.StorageVolume, error) {
	return b.luns[pool], nil
}

// The LUNs of an iSCSI pool can be attached by their stable path; no other
// device of the host can, not even by an administrator.
func TestCreateDiskWithABlockVolume(t *testing.T) {
	const folder = "/dev/disk/by-path"
	const mine, other = folder + "/ip-nas-iscsi-iqn.a:one-lun-1", folder + "/ip-nas-iscsi-iqn.a:one-lun-2"
	h, _, _ := setupProbeTest(t)
	b := &lunBackend{
		attachVolumeBackend: &attachVolumeBackend{
			probeMockBackend: h.compute.(*probeMockBackend),
			paths:            map[string]string{"san/unit:0:0:1": mine, "san/unit:0:0:2": other},
		},
		luns: map[string][]models.StorageVolume{"san": {
			{Pool: "san", Name: "unit:0:0:1", Path: mine}, {Pool: "san", Name: "unit:0:0:2", Path: other},
		}},
	}
	// Two iSCSI pools have the same folder.
	b.pools = append(b.pools, models.StoragePool{Name: "san", Path: folder, State: "active"},
		models.StoragePool{Name: "san2", Path: folder, State: "active"})
	h.compute = b
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{"san/unit:0:0:1": {Owner: "alice"}, "san/unit:0:0:2": {Owner: "bob"}})
	allowed := []string{"san"}
	if _, err := h.userStore.Update("alice", models.UpdateUserRequest{AllowedPools: &allowed}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		user, role, source string
		want               int
	}{
		{"alice", models.RoleOperator, mine, http.StatusOK},
		{"alice", models.RoleOperator, other, http.StatusForbidden},
		{"admin", models.RoleAdmin, other, http.StatusOK},
		{"admin", models.RoleAdmin, "/dev/sda", http.StatusForbidden},
		{"admin", models.RoleAdmin, folder + "/pci-0000:00:1f.2-ata-1", http.StatusForbidden},
	} {
		body, _ := json.Marshal(models.AttachDiskRequest{Source: c.source, Device: "disk", Force: true})
		req := httptest.NewRequest(http.MethodPost, "/api/vms/vm-alice/disks", bytes.NewReader(body))
		req.Header.Set("X-User", c.user)
		req.Header.Set("X-Role", c.role)
		ctx := chi.NewRouteContext()
		ctx.URLParams.Add("id", "vm-alice")
		rec := httptest.NewRecorder()
		h.CreateDisk(rec, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx)))
		if rec.Code != c.want {
			t.Errorf("%s attaching %s: status %d, want %d: %s", c.user, c.source, rec.Code, c.want, rec.Body)
		}
	}
	b.pools[len(b.pools)-1].State = "unavailable"
	if _, _, err := h.blockVolume(folder + "/ip-nas-iscsi-iqn.b:two-lun-1"); !errors.Is(err, compute.ErrPoolDown) {
		t.Errorf("a disk that may be in a pool that is down: %v, want ErrPoolDown", err)
	}
	if want := []string{mine, other}; !slices.Equal(b.attached, want) {
		t.Errorf("attached %q, want %q", b.attached, want)
	}
}

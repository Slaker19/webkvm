package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type untrackedVolumeBackend struct {
	*createContainerBackend
	created bool
}

func (b *untrackedVolumeBackend) CreateStorageVolume(req models.CreateVolumeRequest) (models.StorageVolume, error) {
	b.created = true
	return models.StorageVolume{}, nil
}

func TestCreateVolumeRejectsUntrackedDiskQuota(t *testing.T) {
	for _, q := range []models.Quota{
		{MaxDiskGB: 10},
		{PoolQuotas: map[string]int{"webkvm-incus": 10}},
	} {
		t.Run(qName(q), func(t *testing.T) { testUntrackedVolumeQuota(t, q) })
	}
}

func qName(q models.Quota) string {
	if q.MaxDiskGB > 0 {
		return "global"
	}
	return "pool"
}

func testUntrackedVolumeQuota(t *testing.T, q models.Quota) {
	t.Helper()
	h, backend := newCreateContainerHarness(t, q)
	backend.pools[1].Purpose = compute.PoolPurposeDisk
	fake := &untrackedVolumeBackend{createContainerBackend: backend}
	h.compute = fake
	req := httptest.NewRequest(http.MethodPost, "/api/storage/volumes", strings.NewReader(`{"name":"disk.qcow2","pool":"webkvm-incus","capacity":1}`))
	req.Header.Set("X-User", "carol")
	req.Header.Set("X-Role", models.RoleOperator)
	w := httptest.NewRecorder()
	h.CreateVolume(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403: %s", w.Code, w.Body.String())
	}
	if fake.created {
		t.Fatal("backend created untracked volume")
	}
}

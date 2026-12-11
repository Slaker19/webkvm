package api

import (
	"errors"
	"net/http"
	"testing"

	"webkvm/internal/models"
	"webkvm/internal/volumes"
)

type existingDiskQuotaBackend struct {
	*createContainerBackend
	size          int64
	attachments   []models.VolumeAttachment
	attachmentErr error
}

func (b *existingDiskQuotaBackend) GetStorageVolume(_, _ string) (models.StorageVolume, error) {
	return models.StorageVolume{Capacity: b.size}, nil
}

func (b *existingDiskQuotaBackend) FindVolumeAttachments(_, _ string) ([]models.VolumeAttachment, error) {
	return b.attachments, b.attachmentErr
}

func TestExistingDiskQuota(t *testing.T) {
	for _, tc := range []struct {
		name          string
		size          int64
		mounted       bool
		quota         models.Quota
		attachmentErr bool
		want          int
	}{
		{"oversized", 20, false, models.Quota{MaxDiskGB: 10}, false, http.StatusConflict},
		{"fits without double charge", 5, false, models.Quota{MaxDiskGB: 5}, false, http.StatusCreated},
		{"already counted", 5, true, models.Quota{MaxDiskGB: 10}, false, http.StatusCreated},
		{"pool limit", 20, false, models.Quota{PoolQuotas: map[string]int{"webkvm-disks": 10}}, false, http.StatusConflict},
		{"attachment lookup fails", 5, false, models.Quota{MaxDiskGB: 10}, true, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, base := newCreateContainerHarness(t, tc.quota)
			h.reservations = newQuotaReservations()
			allowed := []string{"webkvm-disks"}
			if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedPools: &allowed}); err != nil {
				t.Fatal(err)
			}
			b := &existingDiskQuotaBackend{createContainerBackend: base, size: tc.size << 30}
			if tc.attachmentErr {
				b.attachmentErr = errors.New("unavailable")
			}
			if tc.mounted {
				b.attachments = []models.VolumeAttachment{{VMID: "old"}}
				b.vms = []models.VM{{ID: "old", OwnerID: "carol", Disks: []models.DiskInfo{{Device: "disk", Pool: "webkvm-disks", Source: "/pool/disk.qcow2", SizeGB: 8}}}}
			}
			// The disk belongs to carol: ownership is now a precondition for
			// using an existing volume, and this test is about quota.
			store, err := volumes.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Set("webkvm-disks", "disk.qcow2", volumes.Owner{Owner: "carol"}); err != nil {
				t.Fatal(err)
			}
			h.volumeOwners = store
			h.compute = b
			rec := postCreateVM(t, h, models.CreateVMRequest{Name: "newvm", DiskGB: 1, ExistingDiskPool: "webkvm-disks", ExistingDiskName: "disk.qcow2"}, "carol", models.RoleOperator)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want == http.StatusConflict && len(b.created) != 0 {
				t.Fatal("VM created despite quota")
			}
		})
	}
}

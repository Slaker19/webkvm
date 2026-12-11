package api

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type importQuotaBackend struct {
	*createContainerBackend
	dir                string
	imported           models.VM
	volumes            map[string]int64
	deleted            bool
	cleanup, published bool
}

func (b *importQuotaBackend) GetPoolPath(string) (string, error) { return b.dir, nil }

func (b *importQuotaBackend) ImportDomain(_, name, pool string, opts compute.ImportOpts) (string, string, []string, error) {
	b.imported = models.VM{ID: "new", Name: name, Disks: []models.DiskInfo{
		{Device: "disk", Pool: pool, Source: "/pool/imported.qcow2", SizeGB: 2},
		{Device: "disk", Pool: pool, Source: "/pool/imported-2.qcow2", SizeGB: 2},
	}}
	opts.OnArtifacts(pool, []string{"imported.qcow2", "imported-2.qcow2"}, func() error {
		if !b.deleted {
			return fmt.Errorf("domain still defined")
		}
		b.cleanup = true
		return nil
	})
	return b.imported.ID, name, nil, nil
}

func (b *importQuotaBackend) GetDomain(string) (models.VM, error) { return b.imported, nil }

func (b *importQuotaBackend) GetStorageVolume(pool, name string) (models.StorageVolume, error) {
	size, ok := b.volumes[pool+"/"+name]
	if !ok {
		return models.StorageVolume{}, fmt.Errorf("unexpected lookup %s/%s", pool, name)
	}
	return models.StorageVolume{Allocated: size << 30}, nil
}

func (b *importQuotaBackend) DeleteDomain(id string) error {
	if id != b.imported.ID {
		return fmt.Errorf("unexpected domain %s", id)
	}
	b.deleted = true
	return nil
}

func (b *importQuotaBackend) UpdateVMMeta(_ string, _ models.VMMetaUpdate) (models.VMMeta, error) {
	b.published = true
	b.imported.OwnerID = "carol"
	b.vms = append(b.vms, b.imported)
	return models.VMMeta{}, nil
}

func TestImportPostWriteQuota(t *testing.T) {
	for _, tc := range []struct {
		name       string
		secondSize int64
		reject     bool
	}{
		{"exact quota", 2, false},
		{"second disk exceeds quota", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const pool = "webkvm-disks"
			h, base := newCreateContainerHarness(t, models.Quota{PoolQuotas: map[string]int{pool: 10}},
				models.VM{OwnerID: "carol", Disks: []models.DiskInfo{{Device: "disk", Pool: pool, SizeGB: 6}}})
			allowed := []string{pool}
			if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedPools: &allowed}); err != nil {
				t.Fatal(err)
			}
			b := &importQuotaBackend{createContainerBackend: base, dir: t.TempDir(), volumes: map[string]int64{
				pool + "/imported.qcow2": 2, pool + "/imported-2.qcow2": tc.secondSize,
			}}
			h.compute = b

			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			if err := mw.WriteField("name", "imported"); err != nil {
				t.Fatal(err)
			}
			if err := mw.WriteField("pool", pool); err != nil {
				t.Fatal(err)
			}
			part, err := mw.CreateFormFile("file", "backup.tar")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write([]byte("mock import")); err != nil {
				t.Fatal(err)
			}
			if err := mw.Close(); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/vms/import", &body)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			req.Header.Set("X-User", "carol")
			req.Header.Set("X-Role", models.RoleOperator)
			rec := httptest.NewRecorder()
			h.ImportVM(rec, req)

			want := http.StatusCreated
			if tc.reject {
				want = http.StatusConflict
			}
			if rec.Code != want || b.cleanup != tc.reject || b.deleted != tc.reject || b.published == tc.reject {
				t.Fatalf("status %d (want %d), cleanup=%v deleted=%v published=%v: %s", rec.Code, want, b.cleanup, b.deleted, b.published, rec.Body.String())
			}
		})
	}
}

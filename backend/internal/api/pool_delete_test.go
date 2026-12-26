package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/audit"
	"webkvm/internal/models"
)

// goneBackend has a pool on a disk that is no longer there.
type goneBackend struct {
	fakeVMBackend
	deleted string
}

func (b *goneBackend) ListStorageVolumes(string) ([]models.StorageVolume, error) {
	return nil, errors.New("refresh volume inventory: cannot open directory '/mnt/gone': No such file or directory")
}

func (b *goneBackend) GetPoolPath(name string) (string, error) {
	if name != "gone" {
		return "", errors.New("lookup pool: Storage pool not found")
	}
	return "/mnt/gone", nil
}

func (b *goneBackend) DeletePool(name string) error {
	if name != "gone" {
		return errors.New("lookup pool: Storage pool not found")
	}
	b.deleted = name
	return nil
}

func TestDeletePoolThatCannotBeRead(t *testing.T) {
	aud, err := audit.New(filepath.Join(t.TempDir(), "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	remove := func(b *goneBackend, name string) int {
		r := chi.NewRouter()
		r.Delete("/pools/{name}", (&Handler{audit: aud, compute: b}).DeletePool)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/pools/"+name, nil))
		return rec.Code
	}
	free := &goneBackend{fakeVMBackend: fakeVMBackend{vms: []models.VM{vmWithDisk("other", models.VMStateRunning, "/mnt/gone2/a.qcow2")}}}
	if code := remove(free, "gone"); code != http.StatusOK || free.deleted != "gone" {
		t.Errorf("a pool without its folder was not deleted: %d", code)
	}
	if code := remove(free, "nothing"); code != http.StatusNotFound {
		t.Errorf("unknown pool: %d", code)
	}
	used := &goneBackend{fakeVMBackend: fakeVMBackend{vms: []models.VM{vmWithDisk("web", models.VMStateShutoff, "/mnt/gone/web.qcow2")}}}
	if code := remove(used, "gone"); code != http.StatusConflict || used.deleted != "" {
		t.Errorf("a pool with the disk of a VM was deleted: %d", code)
	}
}

func (b *goneBackend) PoolAttachments(name string) ([]models.VolumeAttachment, error) {
	root, err := b.GetPoolPath(name)
	if err != nil {
		return nil, err
	}
	var result []models.VolumeAttachment
	for _, vm := range b.vms {
		for _, disk := range vm.Disks {
			if rel, err := filepath.Rel(root, disk.Source); err == nil && filepath.IsLocal(rel) {
				result = append(result, models.VolumeAttachment{VMID: vm.ID, VMName: vm.Name})
			}
		}
	}
	return result, nil
}

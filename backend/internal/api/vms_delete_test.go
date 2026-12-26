package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/models"
)

type deleteTestBackend struct {
	compute.Backend
	vm models.VM
}

func (b *deleteTestBackend) GetDomain(id string) (models.VM, error)  { return b.vm, nil }
func (b *deleteTestBackend) GetVMMeta(string) (models.VMMeta, error) { return models.VMMeta{}, nil }
func (b *deleteTestBackend) DeleteDomain(id string) error            { return nil }
func (b *deleteTestBackend) SnapshotDiskVolumes(string) ([]models.DiskVolumeRef, error) {
	return nil, nil
}
func (b *deleteTestBackend) DeleteVMDiskFiles([]models.DiskVolumeRef) ([]string, []string, error) {
	return nil, nil, nil
}

func (b *deleteTestBackend) RemoveUnusedSeedISO(path string) (bool, error) {
	err := os.Remove(path)
	return err == nil, err
}

// TestDeleteVM_RemovesCloudInitSeedISO is a regression test for a disk
// leak found during a live audit: cloud-init seed ISOs live outside
// every storage pool, so deleting a VM with ?disks=true removed its
// qcow2 but left seed-<vm>.iso orphaned on disk forever. The seed that
// must be cleaned up is the one attached to the VM, not one guessed
// from its current name.
func TestDeleteVM_RemovesCloudInitSeedISO(t *testing.T) {
	// The seed holds credentials: it goes too when the disks are kept.
	for query, want := range map[string]int{"?disks=true": 1, "": 0} {
		t.Run(query, func(t *testing.T) { testDeleteRemovesSeed(t, query, want) })
	}
}

func testDeleteRemovesSeed(t *testing.T, query string, reported int) {
	dataDir := t.TempDir()
	ciDir := filepath.Join(dataDir, "cloudinit")
	if err := os.MkdirAll(ciDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seedPath := filepath.Join(ciDir, "seed-audit-poc.iso")
	if err := os.WriteFile(seedPath, []byte("fake iso"), 0o644); err != nil {
		t.Fatal(err)
	}

	otherSeed := filepath.Join(ciDir, "seed-renamed.iso")
	if err := os.WriteFile(otherSeed, []byte("other seed"), 0o644); err != nil {
		t.Fatal(err)
	}

	be := &deleteTestBackend{vm: models.VM{
		ID:   "audit-poc",
		Name: "renamed",
		Disks: []models.DiskInfo{
			{Device: "disk", Name: "audit-poc.qcow2"},
			{Device: "cdrom", Name: "seed-audit-poc.iso", Source: seedPath},
		},
	}}
	h := &Handler{cfg: &config.Config{DataDir: dataDir}, compute: be}

	req := httptest.NewRequest(http.MethodDelete, "/api/vms/audit-poc"+query, nil)
	req.Header.Set("X-User", "admin")
	req.Header.Set("X-Role", string(models.RoleAdmin))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "audit-poc")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rr := httptest.NewRecorder()
	h.DeleteVM(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (body=%s)", rr.Code, rr.Body.String())
	}
	if _, err := os.Stat(seedPath); !os.IsNotExist(err) {
		t.Errorf("expected cloud-init seed ISO %s to be removed, stat err = %v", seedPath, err)
	}
	var res struct {
		DisksDeleted []string `json:"disks_deleted"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &res); err != nil || len(res.DisksDeleted) != reported {
		t.Errorf("answer %s: %v", rr.Body, err)
	}
	if got, err := os.ReadFile(otherSeed); err != nil || string(got) != "other seed" {
		t.Fatalf("unattached seed changed: %q, err=%v", got, err)
	}
}

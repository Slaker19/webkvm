package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

type idmapFakeBackend struct {
	compute.Backend
	vm              models.VM
	pools           []models.StoragePool
	created         []models.CreateVMRequest
	updated         []models.UpdateVMRequest
	attachedDisks   []models.AttachDiskRequest
	attachedFolders []models.AttachSharedFolderRequest
	updateErr       error
}

func (b *idmapFakeBackend) HasContainerBackend() bool { return true }
func (b *idmapFakeBackend) ListStoragePools() ([]models.StoragePool, error) {
	return b.pools, nil
}
func (b *idmapFakeBackend) DiskPoolName() string              { return "webkvm-disks" }
func (b *idmapFakeBackend) ListDomains() ([]models.VM, error) { return []models.VM{b.vm}, nil }
func (b *idmapFakeBackend) GetDomain(id string) (models.VM, error) {
	return b.vm, nil
}
func (b *idmapFakeBackend) CreateDomain(req models.CreateVMRequest) (models.VM, error) {
	b.created = append(b.created, req)
	return models.VM{ID: req.Name, Name: req.Name, Hypervisor: "incus", Type: "container", RawIDMap: req.RawIDMap}, nil
}
func (b *idmapFakeBackend) UpdateDomain(id string, req models.UpdateVMRequest) (models.VM, error) {
	if b.updateErr != nil {
		return models.VM{}, b.updateErr
	}
	b.updated = append(b.updated, req)
	vm := b.vm
	if req.RawIDMap != nil {
		vm.RawIDMap = *req.RawIDMap
	}
	return vm, nil
}
func (b *idmapFakeBackend) GetVMMeta(string) (models.VMMeta, error) { return models.VMMeta{}, nil }
func (b *idmapFakeBackend) UpdateVMMeta(id string, upd models.VMMetaUpdate) (models.VMMeta, error) {
	return models.VMMeta{}, nil
}
func (b *idmapFakeBackend) AttachDisk(id string, req models.AttachDiskRequest) error {
	b.attachedDisks = append(b.attachedDisks, req)
	return nil
}
func (b *idmapFakeBackend) AttachSharedFolder(id, hostPath, tag string, readOnly, shift bool) error {
	b.attachedFolders = append(b.attachedFolders, models.AttachSharedFolderRequest{
		HostPath: hostPath, Tag: tag, ReadOnly: readOnly, Shift: shift,
	})
	return nil
}

func TestIDMapAPI_CreateAndUpdateContainer(t *testing.T) {
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	us, err := user.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	poolDir := t.TempDir()
	shareDir := filepath.Join(poolDir, "nfs-share")
	if err := os.MkdirAll(shareDir, 0755); err != nil {
		t.Fatal(err)
	}
	be := &idmapFakeBackend{
		vm: models.VM{ID: "ct1", Name: "ct1", Type: "container", Hypervisor: "incus"},
		pools: []models.StoragePool{
			{Name: "webkvm-disks", Purpose: compute.PoolPurposeDisk, State: "active", Path: poolDir},
			{Name: "webkvm-incus", Purpose: compute.PoolPurposeContainer, State: "created"},
		},
	}
	h := &Handler{userStore: us, compute: be, cfg: &config.Config{IncusEnabled: true}}

	// 1. Create privileged container with raw.idmap -> 400
	priv := true
	body, _ := json.Marshal(models.CreateVMRequest{
		Name:       "ct-priv",
		Type:       "container",
		Image:      "images:debian/12",
		DiskGB:     8,
		Privileged: &priv,
		RawIDMap:   "both 1000 1000",
	})
	rec := httptest.NewRecorder()
	h.CreateVM(rec, reqWithRole(http.MethodPost, "/api/vms", body, models.RoleAdmin))
	if rec.Code != http.StatusBadRequest || !strings.Contains(strings.ToLower(rec.Body.String()), "privileged") {
		t.Fatalf("privileged raw.idmap create = %d %s, want 400", rec.Code, rec.Body.String())
	}

	// 2. Create with invalid raw.idmap syntax -> 400
	badBody, _ := json.Marshal(models.CreateVMRequest{
		Name:     "ct-bad",
		Type:     "container",
		Image:    "images:debian/12",
		DiskGB:   8,
		RawIDMap: "user 1000 1000",
	})
	rec = httptest.NewRecorder()
	h.CreateVM(rec, reqWithRole(http.MethodPost, "/api/vms", badBody, models.RoleAdmin))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid raw.idmap create = %d %s, want 400", rec.Code, rec.Body.String())
	}

	// 3. Create unprivileged container with valid raw.idmap -> 201
	unpriv := false
	okBody, _ := json.Marshal(models.CreateVMRequest{
		Name:       "ct-ok",
		Type:       "container",
		Image:      "images:debian/12",
		DiskGB:     8,
		Privileged: &unpriv,
		RawIDMap:   "both 1000 1000",
	})
	rec = httptest.NewRecorder()
	h.CreateVM(rec, reqWithRole(http.MethodPost, "/api/vms", okBody, models.RoleAdmin))
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid raw.idmap create = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(be.created) != 1 || be.created[0].RawIDMap != "both 1000 1000" {
		t.Fatalf("created = %+v", be.created)
	}

	// 4. UpdateVM with invalid raw.idmap -> 400
	r := chi.NewRouter()
	r.Route("/api/vms/{id}", func(r chi.Router) { h.mountVMRoutes(r, modeLocal) })

	patchBad, _ := json.Marshal(map[string]any{"raw_idmap": "uid 200-100 100-200"})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodPatch, "/api/vms/ct1", patchBad, models.RoleAdmin))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH bad raw.idmap = %d %s, want 400", rec.Code, rec.Body.String())
	}

	// 5. UpdateVM when backend rejects privileged container -> 400
	be.updateErr = compute.ErrInvalidInput
	patchGood, _ := json.Marshal(map[string]any{"raw_idmap": "both 1000 1000"})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodPatch, "/api/vms/ct1", patchGood, models.RoleAdmin))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH ErrInvalidInput = %d %s, want 400", rec.Code, rec.Body.String())
	}
	be.updateErr = nil

	// 6. AttachDisk with shift=true (bind mount directory inside pool): non-admin -> 403, admin -> 200
	shiftBody, _ := json.Marshal(models.AttachDiskRequest{
		Source: shareDir,
		Path:   "/mnt/share",
		Shift:  true,
	})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodPost, "/api/vms/ct1/disks", shiftBody, models.RoleOperator))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("operator shift bind-mount = %d %s, want 403", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodPost, "/api/vms/ct1/disks", shiftBody, models.RoleAdmin))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin shift bind-mount = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if len(be.attachedDisks) != 1 || !be.attachedDisks[0].Shift || be.attachedDisks[0].Path != "/mnt/share" {
		t.Fatalf("attachedDisks = %+v", be.attachedDisks)
	}

	// 7. AttachSharedFolder with shift=true -> 200
	sfBody, _ := json.Marshal(models.AttachSharedFolderRequest{
		HostPath: shareDir,
		Tag:      "nfs",
		Shift:    true,
	})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodPost, "/api/vms/ct1/shared-folders", sfBody, models.RoleAdmin))
	if rec.Code != http.StatusOK {
		t.Fatalf("shared-folder shift=true = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if len(be.attachedFolders) != 1 || !be.attachedFolders[0].Shift {
		t.Fatalf("attachedFolders = %+v", be.attachedFolders)
	}
}

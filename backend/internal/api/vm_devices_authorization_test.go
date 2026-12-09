package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/models"
	"webkvm/internal/volumes"
)

type attachAuthorizationBackend struct {
	*updateDiskBackend
	attached []models.AttachDiskRequest
}

func (b *attachAuthorizationBackend) AttachDisk(_ string, req models.AttachDiskRequest) error {
	b.attached = append(b.attached, req)
	return nil
}

func TestDiskSourceAuthorization(t *testing.T) {
	h, diskA, diskB := setupProbeTest(t)
	be := &attachAuthorizationBackend{updateDiskBackend: &updateDiskBackend{probeMockBackend: h.compute.(*probeMockBackend)}}
	h.compute = be
	vm := be.vms["vm-alice"]
	vm.Hypervisor = "kvm"
	vm.Disks = append(vm.Disks, models.DiskInfo{Target: "sda", Device: "cdrom", Type: "file", ReadOnly: true})
	be.vms["vm-alice"] = vm
	isoDir := t.TempDir()
	be.pools = append(be.pools, models.StoragePool{Name: "install", Path: isoDir, Purpose: "iso"})
	allowed := []string{"poolA", "install"}
	if _, err := h.userStore.Update("alice", models.UpdateUserRequest{AllowedPools: &allowed}); err != nil {
		t.Fatal(err)
	}

	foreign := filepath.Join(filepath.Dir(diskA), "foreign.IMG")
	owned := filepath.Join(filepath.Dir(diskA), "mine.img")
	detached := filepath.Join(filepath.Dir(diskA), "detached.qcow2")
	foreignISO := filepath.Join(filepath.Dir(diskA), "foreign.iso")
	registeredISO := filepath.Join(isoDir, "registered.iso")
	sharedISO := filepath.Join(isoDir, "installer.ISO")
	rawMedia := filepath.Join(isoDir, "installer.img")
	for _, p := range []string{foreign, owned, detached, foreignISO, registeredISO, sharedISO, rawMedia} {
		if err := os.WriteFile(p, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(isoDir, "alias.iso")
	if err := os.Symlink(foreign, alias); err != nil {
		t.Fatal(err)
	}
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"poolA/foreign.IMG":      {Owner: "bob"},
		"poolA/mine.img":         {Owner: "alice"},
		"install/registered.iso": {Owner: "bob"},
	})

	mux := chi.NewRouter()
	mux.Post("/vms/{id}/disks", h.CreateDisk)
	mux.Put("/vms/{id}/disks/{dev}", h.UpdateDisk)
	for _, tc := range []struct {
		name, source, device, target, role string
		want                               int
	}{
		{name: "foreign raw", source: foreign, device: "cdrom", want: 403},
		{name: "unregistered detached disk", source: detached, device: "cdrom", want: 403},
		{name: "ISO outside ISO pool", source: foreignISO, device: "cdrom", want: 403},
		{name: "registered ISO", source: registeredISO, device: "cdrom", want: 403},
		{name: "ISO symlink to foreign raw disk", source: alias, device: "cdrom", want: 403},
		{name: "shared ISO", source: sharedISO, device: "cdrom", want: 200},
		{name: "shared ISO as writable disk", source: sharedISO, device: "disk", want: 403},
		{name: "raw boot media still requires ownership", source: rawMedia, device: "cdrom", want: 403},
		{name: "owned raw", source: owned, device: "cdrom", want: 200},
		{name: "administrator raw", source: foreign, device: "cdrom", role: models.RoleAdmin, want: 200},
		{name: "pool ACL", source: diskB, device: "cdrom", want: 403},
		{name: "foreign replacement", source: foreign, target: "vda", want: 403},
		{name: "foreign optical replacement", source: foreignISO, target: "sda", want: 403},
		{name: "shared ISO replacement", source: sharedISO, target: "sda", want: 200},
		{name: "shared ISO replacing writable disk", source: sharedISO, target: "vda", want: 403},
		{name: "optical eject", target: "sda", want: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			method, path := http.MethodPost, "/vms/vm-alice/disks"
			if tc.target != "" {
				method, path = http.MethodPut, path+"/"+tc.target
			}
			body, err := json.Marshal(models.AttachDiskRequest{Source: tc.source, Device: tc.device, Force: true})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(method, path, bytes.NewReader(body))
			req.Header.Set("X-User", "alice")
			req.Header.Set("X-Role", models.RoleOperator)
			if tc.role != "" {
				req.Header.Set("X-Role", tc.role)
			}
			be.attached, be.updated = nil, nil
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
			calls := len(be.attached) + len(be.updated)
			if (tc.want == http.StatusOK && calls != 1) || (tc.want != http.StatusOK && calls != 0) {
				t.Fatalf("backend calls = %d for status %d", calls, rec.Code)
			}
		})
	}
}

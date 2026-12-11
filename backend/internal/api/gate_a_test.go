package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/volumes"
)

type updateDiskBackend struct {
	*probeMockBackend
	updated []string
}

func (b *updateDiskBackend) UpdateDiskSource(id, dev, src string, mediaOnly bool) error {
	b.updated = append(b.updated, id+":"+dev+":"+src)
	return nil
}

func callUpdateDisk(h *Handler, vm, user, role, source string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"source": source})
	req := httptest.NewRequest(http.MethodPut, "/api/vms/"+vm+"/disks/vda", bytes.NewReader(body))
	req.Header.Set("X-User", user)
	req.Header.Set("X-Role", role)
	req.Header.Set("Content-Type", "application/json")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", vm)
	rctx.URLParams.Add("dev", "vda")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()
	h.UpdateDisk(rec, req)
	return rec
}

func TestUpdateDisk_GateA(t *testing.T) {
	h, diskA, diskB := setupProbeTest(t)
	be := &updateDiskBackend{probeMockBackend: h.compute.(*probeMockBackend)}
	h.compute = be
	allowed := []string{"poolA", "poolB"}
	_, _ = h.userStore.Update("bob", models.UpdateUserRequest{AllowedPools: &allowed})

	// Non-admin, pool outside their ACL.
	if rec := callUpdateDisk(h, "vm-alice", "alice", models.RoleOperator, diskB); rec.Code != http.StatusForbidden {
		t.Fatalf("pool outside ACL: got %d (%s)", rec.Code, rec.Body.String())
	}
	// Non-admin, non-regular file.
	if rec := callUpdateDisk(h, "vm-alice", "alice", models.RoleOperator, "/dev/null"); rec.Code != http.StatusForbidden {
		t.Fatalf("/dev/null: got %d", rec.Code)
	}
	// Admin: still refuses non-regular files.
	if rec := callUpdateDisk(h, "vm-alice", "admin", models.RoleAdmin, "/dev/null"); rec.Code != http.StatusForbidden {
		t.Fatalf("admin /dev/null: got %d", rec.Code)
	}
	// Volume access is checked before the attachment collision guard.
	if rec := callUpdateDisk(h, "vm-bob", "bob", models.RoleOperator, diskA); rec.Code != http.StatusForbidden {
		t.Fatalf("foreign disk: got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := callUpdateDisk(h, "vm-bob", "admin", models.RoleAdmin, diskA); rec.Code != http.StatusConflict {
		t.Fatalf("admin attached elsewhere: got %d", rec.Code)
	}
	if len(be.updated) != 0 {
		t.Fatalf("backend reached despite rejection: %v", be.updated)
	}
	// Positive: own disk re-attached.
	if rec := callUpdateDisk(h, "vm-alice", "alice", models.RoleOperator, diskA); rec.Code != http.StatusOK {
		t.Fatalf("own disk: got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestUpdateDiskVolumeAccess(t *testing.T) {
	h, diskA, _ := setupProbeTest(t)
	be := &updateDiskBackend{probeMockBackend: h.compute.(*probeMockBackend)}
	h.compute = be
	// Shared ISOs are only shared out of a pool designated for ISO media.
	be.pools[0].Purpose = compute.PoolPurposeISO
	groups := []string{"team"}
	if _, err := h.userStore.Update("alice", models.UpdateUserRequest{AllowedGroups: &groups}); err != nil {
		t.Fatal(err)
	}
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"poolA/foreign.qcow2": {Owner: "bob"},
		"poolA/owner.qcow2":   {Owner: "alice"},
		"poolA/team.qcow2":    {Owner: "bob", Groups: groups},
		"poolA/private.iso":   {Owner: "bob"},
	})
	dir := filepath.Dir(diskA)
	for _, name := range []string{"foreign.qcow2", "owner.qcow2", "team.qcow2", "unknown.qcow2", "installer.iso", "private.iso"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("owner.qcow2", filepath.Join(dir, "owner-link.qcow2")); err != nil {
		t.Fatal(err)
	}
	vm := be.vms["vm-alice"]
	for _, tc := range []struct {
		label, name, device, role string
		status                    int
	}{
		{"foreign detached", "foreign.qcow2", "disk", models.RoleOperator, http.StatusForbidden},
		{"unregistered detached", "unknown.qcow2", "disk", models.RoleOperator, http.StatusForbidden},
		{"owner", "owner.qcow2", "disk", models.RoleOperator, http.StatusOK},
		{"group", "team.qcow2", "disk", models.RoleOperator, http.StatusOK},
		{"administrator", "foreign.qcow2", "disk", models.RoleAdmin, http.StatusOK},
		{"shared ISO", "installer.iso", "cdrom", models.RoleOperator, http.StatusOK},
		{"ISO on writable disk", "installer.iso", "disk", models.RoleOperator, http.StatusForbidden},
		{"owned ISO on optical drive", "private.iso", "cdrom", models.RoleOperator, http.StatusForbidden},
		{"eject", "", "cdrom", models.RoleOperator, http.StatusOK},
		{"canonical source", "owner-link.qcow2", "disk", models.RoleOperator, http.StatusOK},
	} {
		t.Run(tc.label, func(t *testing.T) {
			be.updated = nil
			vm.Disks = []models.DiskInfo{{Target: "vda", Device: tc.device}}
			be.vms[vm.ID] = vm
			var source string
			if tc.name != "" {
				source = filepath.Join(dir, tc.name)
			}
			rec := callUpdateDisk(h, vm.ID, "alice", tc.role, source)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
			if tc.status != http.StatusOK {
				if len(be.updated) != 0 {
					t.Fatalf("backend reached despite rejection: %v", be.updated)
				}
				return
			}
			if tc.name == "owner-link.qcow2" {
				source = filepath.Join(dir, "owner.qcow2")
			}
			if want := vm.ID + ":vda:" + source; len(be.updated) != 1 || be.updated[0] != want {
				t.Fatalf("backend updates = %v, want [%s]", be.updated, want)
			}
		})
	}
}

func TestCreateUploadFile_NeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "x.iso")
	f, err := createUploadFile(dest, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("original")
	f.Close()
	_, err = createUploadFile(dest, 0o666)
	if err == nil || uploadCreateStatus(err) != http.StatusConflict {
		t.Fatalf("expected 409-mapped error, got %v", err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "original" {
		t.Fatal("existing file was modified")
	}
	// A symlink planted in the pool must not be followed.
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("keep"), 0o600)
	os.Symlink(victim, filepath.Join(dir, "link.iso"))
	if _, err := createUploadFile(filepath.Join(dir, "link.iso"), 0o666); err == nil {
		t.Fatal("followed symlink")
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatal("symlink target modified")
	}
}

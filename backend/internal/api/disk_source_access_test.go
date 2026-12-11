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

type diskSourceAccessBackend struct {
	*probeMockBackend
	source    string
	mediaOnly bool
}

func (b *diskSourceAccessBackend) AttachDisk(_ string, req models.AttachDiskRequest) error {
	b.source, b.mediaOnly = req.Source, req.SharedMediaOnly
	return nil
}

func (b *diskSourceAccessBackend) UpdateDiskSource(_, _, source string, mediaOnly bool) error {
	b.source, b.mediaOnly = source, mediaOnly
	return nil
}

func TestDiskSourceAccess(t *testing.T) {
	h, diskA, _ := setupProbeTest(t)
	be := &diskSourceAccessBackend{probeMockBackend: h.compute.(*probeMockBackend)}
	h.compute = be
	be.pools[0].Purpose = "disk,iso"
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"poolA/foreign.IMG":   {Owner: "bob"},
		"poolA/foreign.qcow2": {Owner: "bob"},
		"poolA/private.iso":   {Owner: "bob"},
		"poolA/own.img":       {Owner: "alice"},
		"poolA/team.qcow2":    {Owner: "bob", Groups: []string{"team"}},
	})
	groups := []string{"team"}
	if _, err := h.userStore.Update("alice", models.UpdateUserRequest{AllowedGroups: &groups}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(diskA)
	for _, name := range []string{"foreign.IMG", "foreign.qcow2", "private.iso", "own.img", "team.qcow2", "shared.ISO", "unknown.qcow2"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("foreign.IMG", filepath.Join(dir, "alias.iso")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, source, device string
		want                 int
		mediaOnly            bool
	}{
		{"foreign raw image as CD-ROM", "foreign.IMG", "cdrom", 403, false},
		{"foreign disk as CD-ROM", "foreign.qcow2", "cdrom", 403, false},
		{"foreign disk swap", "foreign.qcow2", "", 403, false},
		{"unassigned disk swap", "unknown.qcow2", "", 403, false},
		{"foreign ISO in library", "private.iso", "cdrom", 403, false},
		{"foreign ISO swap", "private.iso", "", 403, false},
		{"ISO alias to foreign disk", "alias.iso", "cdrom", 403, false},
		{"own raw image via media picker", "own.img", "cdrom", 200, false},
		{"group disk swap", "team.qcow2", "", 200, false},
		{"shared ISO attachment", "shared.ISO", "cdrom", 200, true},
		{"shared ISO swap", "shared.ISO", "", 200, true},
		{"shared ISO as writable disk", "shared.ISO", "disk", 403, false},
		{"eject", "", "", 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source string
			if tc.source != "" {
				source = filepath.Join(dir, tc.source)
			}
			be.source, be.mediaOnly = "not called", false
			router := chi.NewRouter()
			router.Post("/vms/{id}/disks", h.CreateDisk)
			router.Put("/vms/{id}/disks/{dev}", h.UpdateDisk)
			method, url := http.MethodPost, "/vms/vm-alice/disks"
			if tc.device == "" {
				method, url = http.MethodPut, url+"/sda"
			}
			body, _ := json.Marshal(models.AttachDiskRequest{Source: source, Device: tc.device, Force: true})
			req := httptest.NewRequest(method, url, bytes.NewReader(body))
			req.Header.Set("X-User", "alice")
			req.Header.Set("X-Role", models.RoleOperator)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("HTTP %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want == http.StatusOK {
				if be.source != source || be.mediaOnly != tc.mediaOnly {
					t.Fatalf("backend source = %q, mediaOnly = %v", be.source, be.mediaOnly)
				}
			} else if be.source != "not called" {
				t.Fatal("denied request reached the backend")
			}
		})
	}
}

package api

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/models"
	"webkvm/internal/volumes"
)

func postUploadDisk(h *Handler, pool, name, content string) int {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("pool", pool)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write([]byte(content))
	mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/storage/upload-disk", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-User", "admin")
	req.Header.Set("X-Role", "admin")
	rr := httptest.NewRecorder()
	h.UploadDisk(rr, req)
	return rr.Code
}

func TestUploadDisk_ConflictAndMaliciousImage(t *testing.T) {
	needQemuImg(t)
	dir := t.TempDir()
	h := newPoolTestHandlerWithPath(dir, models.StoragePool{Name: "webkvm-disks", Purpose: compute.PoolPurposeDisk})
	if code := postUploadDisk(h, "webkvm-disks", "a.qcow2", realQcow2(t)); code != http.StatusCreated {
		t.Fatalf("first upload: %d", code)
	}
	// Re-upload of a ghost file (on disk, unknown to libvirt) replaces it
	// instead of failing with a permanent "file exists".
	if code := postUploadDisk(h, "webkvm-disks", "a.qcow2", realQcow2(t)); code != http.StatusCreated {
		t.Fatalf("ghost re-upload: got %d, want 201", code)
	}
	// qcow2 with a backing file: 400 and nothing left behind.
	host := filepath.Join(t.TempDir(), "host")
	os.WriteFile(host, make([]byte, 4096), 0o600)
	if code := postUploadDisk(h, "webkvm-disks", "evil.qcow2", backedQcow2(t, host)); code != http.StatusBadRequest {
		t.Fatalf("malicious upload: got %d, want 400", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.qcow2")); err == nil {
		t.Fatal("malicious image left in the pool")
	}
}

// A volume libvirt knows about must never be overwritten in place: it can
// be a VM disk or a base image every linked clone depends on. The storage
// UI has an explicit delete for those.
func TestUploadDisk_RefusesOverwriteOfRegisteredVolume(t *testing.T) {
	needQemuImg(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.qcow2"), []byte("old"), 0o644)
	h := &Handler{compute: &fakePoolBackend{
		pools:    []models.StoragePool{{Name: "webkvm-disks", Purpose: compute.PoolPurposeDisk}},
		poolPath: dir,
		volumes:  map[string]bool{"a.qcow2": true},
	}}
	if code := postUploadDisk(h, "webkvm-disks", "a.qcow2", realQcow2(t)); code != http.StatusConflict {
		t.Fatalf("registered overwrite: got %d, want 409", code)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.qcow2")); string(b) != "old" {
		t.Fatal("registered volume was modified")
	}
}

// A ghost file that some domain still references (volume entry gone but the
// XML points at it) is refused too — deleting it would break that VM.
func TestUploadDisk_RefusesOverwriteOfAttachedGhost(t *testing.T) {
	needQemuImg(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.qcow2"), []byte("old"), 0o644)
	h := &Handler{compute: &fakePoolBackend{
		pools:       []models.StoragePool{{Name: "webkvm-disks", Purpose: compute.PoolPurposeDisk}},
		poolPath:    dir,
		attachments: map[string][]models.VolumeAttachment{"webkvm-disks/a.qcow2": {{VMName: "vm1"}}},
	}}
	if code := postUploadDisk(h, "webkvm-disks", "a.qcow2", realQcow2(t)); code != http.StatusConflict {
		t.Fatalf("attached ghost overwrite: got %d, want 409", code)
	}
}

func TestUploadDisk_RejectsAmbiguousMultipart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		parts []string
	}{
		{"late selector", []string{"file", "pool"}},
		{"duplicate selector", []string{"pool", "pool", "file"}},
		{"duplicate file", []string{"pool", "file", "file"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			h := newPoolTestHandlerWithPath(dir, models.StoragePool{Name: config.DiskPoolName, Purpose: compute.PoolPurposeDisk})
			h.volumeOwners = volumeStore(t, nil)
			var body bytes.Buffer
			mw := multipart.NewWriter(&body)
			for _, part := range tc.parts {
				var err error
				if part == "pool" {
					err = mw.WriteField("pool", config.DiskPoolName)
				} else {
					_, err = mw.CreateFormFile("file", "upload.raw")
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := mw.Close(); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/storage/upload-disk", &body)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			req.Header.Set("X-User", "admin")
			req.Header.Set("X-Role", models.RoleAdmin)
			rr := httptest.NewRecorder()
			h.UploadDisk(rr, req)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", rr.Code, rr.Body.String())
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatalf("rejected upload left files: %v (err: %v)", files, err)
			}
			if len(h.volumeOwners.List()) != 0 {
				t.Fatal("rejected upload registered ownership")
			}
		})
	}
}

type uploadRefreshBackend struct {
	*fakePoolBackend
	refresh func(pool string) error
}

func (b *uploadRefreshBackend) RefreshPool(pool string) error { return b.refresh(pool) }

func TestUploadDisk_PreservesOwnerAssignedDuringRefresh(t *testing.T) {
	const pool, name = "webkvm-disks", "upload.raw"
	dir := t.TempDir()
	h := newPoolTestHandlerWithPath(dir, models.StoragePool{Name: pool, Purpose: compute.PoolPurposeDisk})
	h.volumeOwners = volumeStore(t, nil)
	h.compute = &uploadRefreshBackend{h.compute.(*fakePoolBackend), func(refreshedPool string) error {
		return h.volumeOwners.Set(refreshedPool, name, volumes.Owner{Owner: "alice", Groups: []string{"team"}})
	}}
	if code := postUploadDisk(h, pool, name, "raw disk data"); code != http.StatusConflict {
		t.Fatalf("ownership conflict: got %d, want 409", code)
	}
	o, ok := h.volumeOwners.Get(pool, name)
	if !ok || o.Owner != "alice" || len(o.Groups) != 1 || o.Groups[0] != "team" {
		t.Fatalf("existing ownership changed: %+v", o)
	}
}

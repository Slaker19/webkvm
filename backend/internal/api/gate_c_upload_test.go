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
	"webkvm/internal/models"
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

func TestUploadDisk_RefusesCreationAtReservedPath(t *testing.T) {
	for _, tc := range []struct {
		name    string
		scanErr error
		want    int
	}{
		{name: "referenced", want: http.StatusConflict},
		{name: "scan failure", scanErr: os.ErrPermission, want: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const pool = "webkvm-disks"
			const filename = "reserved.raw"
			dir := t.TempDir()
			h := &Handler{compute: &fakePoolBackend{
				pools:        []models.StoragePool{{Name: pool, Purpose: compute.PoolPurposeDisk}},
				poolPath:     dir,
				attachments:  map[string][]models.VolumeAttachment{pool + "/" + filename: {{VMName: "vm1"}}},
				pathCheckErr: tc.scanErr,
			}}
			if code := postUploadDisk(h, pool, filename, "test data"); code != tc.want {
				t.Fatalf("upload status = %d, want %d", code, tc.want)
			}
			if _, err := os.Stat(filepath.Join(dir, filename)); !os.IsNotExist(err) {
				t.Fatalf("destination should remain absent: %v", err)
			}
		})
	}
}

func TestUploadDisk_RefusesOVAOutputAtReservedPath(t *testing.T) {
	const pool = "webkvm-disks"
	dir := t.TempDir()
	h := &Handler{compute: &fakePoolBackend{
		pools:       []models.StoragePool{{Name: pool, Purpose: compute.PoolPurposeDisk}},
		poolPath:    dir,
		attachments: map[string][]models.VolumeAttachment{pool + "/reserved.qcow2": {{VMName: "vm1"}}},
	}}
	if code := postUploadDisk(h, pool, "reserved.ova", "test data"); code != http.StatusConflict {
		t.Fatalf("upload status = %d, want 409", code)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("reserved output and temporary upload should be absent: %v, %v", entries, err)
	}
}

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"webkvm/internal/diskprobe"
	"webkvm/internal/models"
)

func TestProbeStorageDiskCanonicalPath(t *testing.T) {
	h, disk, _ := setupProbeTest(t)
	link := filepath.Join(filepath.Dir(disk), "alias")
	if err := os.Symlink(disk, link); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "qemu-img"), []byte("#!/bin/sh\nprintf '{\"format\":\"raw\"}'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	for _, deep := range []bool{false, true} {
		body, _ := json.Marshal(map[string]any{"path": link, "deep": deep})
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		req.Header.Set("X-User", "alice")
		req.Header.Set("X-Role", models.RoleOperator)
		rec := httptest.NewRecorder()
		h.ProbeStorageDisk(rec, req)
		var result diskprobe.Result
		if !deep {
			if rec.Code != http.StatusOK {
				t.Fatalf("basic: %d %s", rec.Code, rec.Body.String())
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		} else {
			if rec.Code != http.StatusAccepted {
				t.Fatalf("deep: %d %s", rec.Code, rec.Body.String())
			}
			var job models.DownloadJob
			if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
				t.Fatal(err)
			}
			deadline := time.After(5 * time.Second)
			for {
				jobsMu.Lock()
				j := isoJobs[job.ID]
				done := j != nil && j.Status == "done"
				if done {
					result = j.Result.(diskprobe.Result)
				}
				jobsMu.Unlock()
				if done {
					break
				}
				select {
				case <-deadline:
					t.Fatal("job did not finish")
				case <-time.After(time.Millisecond):
				}
			}
		}
		if result.Path != disk {
			t.Errorf("deep=%v path=%q, want %q", deep, result.Path, disk)
		}
	}
}

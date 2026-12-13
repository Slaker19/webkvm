package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/backupstore"
	"webkvm/internal/config"
)

func TestVerifyRestoreBackupRejectsInvalidFilename(t *testing.T) {
	h := &Handler{backupStore: &backupstore.Store{}, compute: &scopeBackend{}}
	r := chi.NewRouter()
	r.Post("/backup/targets/{id}/verify-restore", h.VerifyRestoreBackup)
	const archive = "webkvm-host-20260625T120000.000000000Z-deadbe-vm.tar.zst"
	for _, tt := range []struct {
		name     string
		filename string
	}{
		{"separator", "nested/" + archive},
		{"parent directory", "../" + archive},
		{"invalid format", "backup.tar.zst"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"vm":"vm","filename":%q}`, tt.filename)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/backup/targets/test/verify-restore", strings.NewReader(body)))
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid filename format") {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestSaveVerifyRecordKeepsFilesInRecordsDir(t *testing.T) {
	dir := t.TempDir()
	h := &Handler{cfg: &config.Config{DataDir: dir}}
	for _, tt := range []struct {
		vm   string
		file string
	}{
		{"vm-a", "vm-a.json"},
		{"nested/vm-b", "nested-vm-b.json"},
	} {
		if err := h.saveVerifyRecord(verifyRecord{VM: tt.vm}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "backup-verify", tt.file)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "backup-verify", "nested")); !os.IsNotExist(err) {
		t.Fatalf("unexpected nested record directory: %v", err)
	}
}

func TestLatestJobArchivePicksTheNewestVMArchive(t *testing.T) {
	jobs := []backupstore.Job{
		{TargetID: "t1", Status: "success", StartedAt: time.Now(), Files: []backupstore.JobFile{
			{Filename: "webkvm-web-old.tar.zst", Kind: "vm", VMID: "web"}}},
		{TargetID: "t1", Status: "error", Files: []backupstore.JobFile{
			{Filename: "webkvm-web-bad.tar.zst", Kind: "vm", VMID: "web"}}},
		{TargetID: "t1", Status: "success", Files: []backupstore.JobFile{
			{Filename: "webkvm-db.tar.zst", Kind: "vm", VMID: "db"},
			{Filename: "webkvm-web-new.tar.zst", Kind: "vm", VMID: "web"},
			{Filename: "config.tar.zst", Kind: "config"}}},
		{TargetID: "t2", Status: "success", Files: []backupstore.JobFile{
			{Filename: "other-target.tar.zst", Kind: "vm", VMID: "web"}}},
	}
	got, ok := latestJobArchive(jobs, "t1", "web")
	if !ok || got != "webkvm-web-old.tar.zst" {
		// The list is newest-first as the store returns it, so the first
		// success wins; a later success for the same VM must not be used.
		t.Fatalf("got %q ok=%v", got, ok)
	}
	if _, ok := latestJobArchive(jobs, "t1", "absent"); ok {
		t.Fatal("an unknown VM must not resolve")
	}
	if _, ok := latestJobArchive(jobs, "t2", "web"); !ok {
		t.Fatal("the archive of the requested target should resolve")
	}
}

func TestSanitizeVerifyNameStaysInTheLibvirtCharset(t *testing.T) {
	for _, in := range []string{"web", "db-01", "vm/with/slash", "..", "a b", "ñandú"} {
		out := sanitizeVerifyName(in)
		if out == "" {
			t.Fatalf("empty name for %q", in)
		}
		if out == "." || out == ".." {
			t.Fatalf("name %q must not be a path segment", out)
		}
		for _, r := range out {
			ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-'
			if !ok {
				t.Fatalf("name %q keeps the rune %q", out, r)
			}
		}
	}
}

func TestVerifiableFilesSkipsConfigAndEmptyVMs(t *testing.T) {
	job := backupstore.Job{Files: []backupstore.JobFile{
		{Filename: "config.tar.zst", Kind: "config"},
		{Filename: "vm-a.tar.zst", Kind: "vm", VMID: "a"},
		{Filename: "vm-empty.tar.zst", Kind: "vm"},
		{Filename: "", Kind: "vm", VMID: "b"},
	}}
	got := verifiableFiles(job)
	if len(got) != 1 || got[0].VMID != "a" {
		t.Fatalf("verifiableFiles = %+v", got)
	}
}

package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/backupstore"
	"webkvm/internal/models"
)

func TestBackupVMNowUsesCanonicalVMID(t *testing.T) {
	const id = "37731291-2222-4333-8444-555555555555"
	dir := t.TempDir()
	store, err := backupstore.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	runner := backupstore.NewRunnerWithConfig(store, dir,
		func() backupstore.BackupConfig { return backupstore.BackupConfig{} },
		func() ([]models.VM, error) { return nil, errors.New("stop test backup") },
		nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	runner.SetAlertFunc(func(string, string, string) { close(done) })
	h := &Handler{backupStore: store, backupRunner: runner, compute: &scopeBackend{vm: models.VM{ID: id, Name: "au-kvm"}}}
	r := chi.NewRouter()
	r.Post("/vms/{id}/backup", h.BackupVMNow)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/vms/au-kvm/backup", strings.NewReader("{}")))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var response struct {
		Job backupstore.Job `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Job.ScopeVMID != id {
		t.Errorf("scope = %q, want %q", response.Job.ScopeVMID, id)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("backup worker did not finish")
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/vms/missing/backup", strings.NewReader("{}")))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing VM: status %d: %s", rec.Code, rec.Body)
	}
}

func TestListVMBackupJobsUsesCanonicalVMID(t *testing.T) {
	const id = "37731291-2222-4333-8444-555555555555"
	store, err := backupstore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	job, err := store.RecordJob(backupstore.Job{Files: []backupstore.JobFile{{VMID: id}}})
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{backupStore: store, compute: &scopeBackend{vm: models.VM{ID: id, Name: "au-kvm"}}}
	r := chi.NewRouter()
	r.Get("/vms/{id}/backup/jobs", h.ListVMBackupJobs)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/vms/au-kvm/backup/jobs", nil))
	var response struct {
		Jobs []backupstore.Job `json:"jobs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || len(response.Jobs) != 1 || response.Jobs[0].ID != job.ID {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	legacy, err := store.RecordJob(backupstore.Job{Files: []backupstore.JobFile{{VMID: "missing"}}})
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/vms/missing/backup/jobs", nil))
	response.Jobs = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || len(response.Jobs) != 1 || response.Jobs[0].ID != legacy.ID {
		t.Fatalf("fallback: status %d: %s", rec.Code, rec.Body)
	}
}

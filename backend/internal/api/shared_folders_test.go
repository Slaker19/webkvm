package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"webkvm/internal/models"
)

func TestAttachSharedFolderRejectsPathOutsideKnownPool(t *testing.T) {
	h := &Handler{compute: &fakePoolBackend{pools: []models.StoragePool{{Path: t.TempDir()}}}}
	payload, err := json.Marshal(models.AttachSharedFolderRequest{HostPath: t.TempDir(), Tag: "share"})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/vms/test-vm/shared-folders", bytes.NewReader(payload))
	rec := httptest.NewRecorder()
	h.AttachSharedFolder(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not inside a known storage pool") {
		t.Fatalf("got %d %q, want 403 with storage pool validation error", rec.Code, rec.Body.String())
	}
}

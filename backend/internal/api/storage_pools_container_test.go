package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"webkvm/internal/config"
	"webkvm/internal/models"
)

// A container pool must not be created as a libvirt dir pool when the Incus
// backend is unavailable: the wizard then offered it as a real container pool
// and the create fell through to KVM.
func TestCreatePool_ContainerWithoutBackendFailsClosed(t *testing.T) {
	be := &createContainerBackend{containerBackend: false}
	h := &Handler{compute: be, cfg: &config.Config{}}
	body, _ := json.Marshal(models.CreatePoolRequest{Name: "lxc-pool", Type: "dir", Purpose: "container"})
	req := httptest.NewRequest(http.MethodPost, "/api/storage/pools", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.CreatePool(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
}

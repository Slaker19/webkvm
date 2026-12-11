package api

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type importCollisionBackend struct{ *importQuotaBackend }

func (b *importCollisionBackend) ImportDomain(_, name, _ string, _ compute.ImportOpts) (string, string, []string, error) {
	return "", "", nil, fmt.Errorf("%w: %q", compute.ErrInstanceExists, name)
}

func TestImportInstanceCollision(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{}, models.VM{})
	allowed := []string{"webkvm-disks"}
	if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedPools: &allowed}); err != nil {
		t.Fatal(err)
	}
	h.compute = &importCollisionBackend{&importQuotaBackend{createContainerBackend: base, dir: t.TempDir()}}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("name", "duplicate"); err != nil {
		t.Fatal(err)
	}
	if err := mw.WriteField("pool", "webkvm-disks"); err != nil {
		t.Fatal(err)
	}
	part, err := mw.CreateFormFile("file", "backup.tar")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("mock import")); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/vms/import", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-User", "carol")
	req.Header.Set("X-Role", models.RoleOperator)
	rec := httptest.NewRecorder()
	h.ImportVM(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "different name") {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
}

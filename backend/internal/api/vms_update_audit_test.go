package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/audit"
	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type updateHardwareBackend struct {
	compute.Backend
	vm models.VM
}

type routedUpdateBackend struct {
	updateHardwareBackend
	meta models.VMMeta
}

func (b *routedUpdateBackend) GetVMMeta(id string) (models.VMMeta, error) {
	if id != b.vm.ID && id != b.vm.Name {
		return models.VMMeta{}, fmt.Errorf("unexpected metadata ID %q", id)
	}
	return b.meta, nil
}

func (b *routedUpdateBackend) UpdateDomain(id string, req models.UpdateVMRequest) (models.VM, error) {
	if id != b.vm.ID {
		return models.VM{}, fmt.Errorf("update used %q instead of canonical ID %q", id, b.vm.ID)
	}
	return b.updateHardwareBackend.UpdateDomain(id, req)
}

func TestUpdateVMStaysOnAuthorizedBackend(t *testing.T) {
	logger, err := audit.New(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logger.Close() })
	kvm := &routedUpdateBackend{
		updateHardwareBackend: updateHardwareBackend{vm: models.VM{
			ID: "kvm-id", Name: "web", Type: "vm", VCPUs: 1,
		}},
		meta: models.VMMeta{OwnerID: "other"},
	}
	incus := &routedUpdateBackend{
		updateHardwareBackend: updateHardwareBackend{vm: models.VM{
			ID: "web", Name: "web", Type: "container", VCPUs: 2,
		}},
		meta: models.VMMeta{OwnerID: "tester"},
	}
	h := &Handler{compute: compute.NewCombined(kvm, incus), audit: logger}
	r := chi.NewRouter()
	r.Route("/vms/{id}", func(r chi.Router) {
		r.Use(h.requireVMOwnership)
		h.mountVMRoutes(r, modeLocal)
	})
	req := httptest.NewRequest(http.MethodPatch, "/vms/web", strings.NewReader(`{"vcpus":4}`))
	req.Header.Set("X-User", "tester")
	req.Header.Set("X-Role", models.RoleOperator)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var vm models.VM
	if err := json.Unmarshal(rec.Body.Bytes(), &vm); err != nil {
		t.Fatal(err)
	}
	if vm.ID != "web" || vm.Type != "container" || vm.VCPUs != 4 || incus.vm.VCPUs != 4 || kvm.vm.VCPUs != 1 {
		t.Fatalf("unexpected update: response = %+v, Incus vCPUs = %d, KVM vCPUs = %d", vm, incus.vm.VCPUs, kvm.vm.VCPUs)
	}
	rows, _, err := logger.List(audit.ListOptions{}, 10, 0)
	if err != nil || len(rows) != 1 || rows[0].Action != "vm.update" {
		t.Fatalf("audit rows = %+v, error = %v", rows, err)
	}
	changes, _ := rows[0].Detail["changes"].(map[string]interface{})
	vcpus, _ := changes["vcpus"].(map[string]interface{})
	if vcpus["from"] != float64(2) || vcpus["to"] != float64(4) {
		t.Fatalf("audit vCPU change = %v, want 2 to 4", vcpus)
	}
}

func (b *updateHardwareBackend) GetDomain(string) (models.VM, error) {
	return b.vm, nil
}

func (b *updateHardwareBackend) UpdateDomain(_ string, req models.UpdateVMRequest) (models.VM, error) {
	b.vm.VCPUs = *req.VCPUs
	return b.vm, nil
}

func TestUpdateVMEnforcesBodyLimitWithoutMiddleware(t *testing.T) {
	h := &Handler{}
	r := chi.NewRouter()
	r.Patch("/api/vms/{id}", h.UpdateVM)
	body := strings.NewReader(strings.Repeat(" ", int(defaultMaxBodyBytes)) + `{"name":""}`)
	req := httptest.NewRequest(http.MethodPatch, "/api/vms/test", http.NoBody)
	req.Body = io.NopCloser(body)
	req.ContentLength = -1
	rec := httptest.NewRecorder()

	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid request body") {
		t.Fatalf("expected a body decoding error, got %d: %s", rec.Code, rec.Body)
	}
}

func TestUpdateVMHardwareResponseAndAudit(t *testing.T) {
	for _, kind := range []string{"container", "vm"} {
		t.Run(kind, func(t *testing.T) {
			logger, err := audit.New(filepath.Join(t.TempDir(), "audit.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = logger.Close() })
			backend := &updateHardwareBackend{vm: models.VM{
				ID: "web", Name: "web", Type: kind, VCPUs: 1, SerialPort: true,
			}}
			h := &Handler{compute: backend, audit: logger}
			r := chi.NewRouter()
			r.Patch("/vms/{id}", h.UpdateVM)
			req := httptest.NewRequest(http.MethodPatch, "/vms/web", strings.NewReader(`{"vcpus":4}`))
			req.Header.Set("X-User", "tester")
			req.Header.Set("X-Role", models.RoleAdmin)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["type"] != kind || body["vcpus"] != float64(4) {
				t.Fatalf("unexpected instance response: %v", body)
			}
			for key, want := range map[string]bool{
				"secure_boot": false, "tpm_enabled": false, "watchdog_enabled": false, "serial_port": true,
			} {
				value, present := body[key]
				if kind == "container" && present || kind == "vm" && value != want {
					t.Errorf("%s in %s response: present=%v, value=%v", key, kind, present, value)
				}
			}
			rows, _, err := logger.List(audit.ListOptions{}, 10, 0)
			if err != nil || len(rows) != 1 || rows[0].Action != "vm.update" {
				t.Fatalf("audit rows = %+v, error = %v", rows, err)
			}
		})
	}
}

// The audit row for a VM update used to carry detail=nil, so the trail could
// not say which VM changed or what changed on it.
func TestVMUpdateAuditRecordsChangedFields(t *testing.T) {
	before := models.VM{ID: "vm-1", Name: "web", Type: "vm", VCPUs: 2, RAMMB: 4096}
	vcpus := 1
	after := models.VM{ID: "vm-1", Name: "web", Type: "vm", VCPUs: 1, RAMMB: 4096}

	detail := vmUpdateAudit(after, before, models.UpdateVMRequest{VCPUs: &vcpus})
	if detail["name"] != "web" || detail["type"] != "vm" {
		t.Fatalf("detail = %+v, want name and type", detail)
	}
	changes, ok := detail["changes"].(map[string]interface{})
	if !ok || len(changes) != 1 {
		t.Fatalf("changes = %+v, want exactly one field", detail["changes"])
	}
	field, ok := changes["vcpus"].(map[string]interface{})
	if !ok || field["from"] != 2 || field["to"] != 1 {
		t.Fatalf("vcpus change = %+v, want from 2 to 1", changes["vcpus"])
	}
}

func TestVMUpdateAuditWithoutSnapshotOmitsFrom(t *testing.T) {
	vcpus := 1
	detail := vmUpdateAudit(models.VM{ID: "vm-1", Name: "web", Type: "vm", VCPUs: 1}, models.VM{}, models.UpdateVMRequest{VCPUs: &vcpus})
	changes, _ := detail["changes"].(map[string]interface{})
	field, _ := changes["vcpus"].(map[string]interface{})
	if field == nil || field["from"] != nil || field["to"] != 1 {
		t.Fatalf("vcpus change = %+v, want from nil to 1", changes["vcpus"])
	}
}

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/metrics"
	"webkvm/internal/models"
)

type scopeBackend struct {
	compute.Backend
	vm         models.VM
	executedID string
}

func (b *scopeBackend) GetDomain(id string) (models.VM, error) {
	if id == b.vm.ID || id == b.vm.Name {
		return b.vm, nil
	}
	return models.VM{}, compute.ErrNotFound
}

func (b *scopeBackend) ListDomains() ([]models.VM, error) {
	return []models.VM{b.vm}, nil
}

func (b *scopeBackend) GetVMMeta(string) (models.VMMeta, error) {
	return models.VMMeta{OwnerID: b.vm.OwnerID}, nil
}

func (b *scopeBackend) GuestExec(id, _ string, _ []string, _ int) (compute.GuestExecResult, error) {
	b.executedID = id
	return compute.GuestExecResult{Exited: true}, nil
}

func TestScopedWorkloadRoutes(t *testing.T) {
	const id = "abcdef01-2222-4333-8444-555555555555"
	kvm := &scopeBackend{vm: models.VM{ID: id, Name: "kvm-instance", Hypervisor: "kvm", OwnerID: "vm-owner", State: models.VMStateRunning}}
	incus := &scopeBackend{vm: models.VM{ID: id, Name: id, Hypervisor: "incus", OwnerID: "container-owner"}}
	combined := compute.NewCombined(kvm, incus)
	if _, err := combined.ListDomains(); err != nil {
		t.Fatal(err)
	}
	store := metrics.NewWorkloadTimeSeriesStore(t.TempDir())
	at := time.Now().Add(-time.Minute)
	add := func(hv string, v float64) {
		store.RecordWorkload(hv, id, at, models.VMMetrics{
			CPU: models.MetricsSeries{Points: []models.MetricsSample{{V: v}}},
		})
	}
	add("kvm", 25)
	add("incus", 75)
	h := &Handler{compute: combined, metricHist: store}
	r := chi.NewRouter()
	r.Route("/api/vms/{id}", func(r chi.Router) { h.mountVMRoutes(r, modeLocalAuthorized) })

	call := func(method, target, name, role string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/vms/"+target, strings.NewReader(`{"path":"/test/command"}`))
		req.Header.Set("X-User", name)
		req.Header.Set("X-Role", role)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s as %s: got %d, want %d: %s", method, target, name, rec.Code, want, rec.Body)
		}
		return rec
	}
	call("POST", id+"/guest/exec", "container-owner", models.RoleOperator, http.StatusForbidden)
	call("POST", id+"/guest/exec?hv=incus", "container-owner", models.RoleOperator, http.StatusBadRequest)
	call("POST", id+"/guest/exec", "vm-owner", models.RoleViewer, http.StatusForbidden)
	call("GET", id+"/metrics/history", "container-owner", models.RoleViewer, http.StatusForbidden)
	if kvm.executedID != "" || incus.executedID != "" {
		t.Fatal("guest command dispatched without authorization")
	}

	call("POST", "kvm-instance/guest/exec", "vm-owner", models.RoleOperator, http.StatusOK)
	if kvm.executedID != id || incus.executedID != "" {
		t.Fatalf("guest command dispatched with KVM ID %q, Incus ID %q", kvm.executedID, incus.executedID)
	}
	checkHistory := func(target, name string, want float64) {
		t.Helper()
		rec := call("GET", target, name, models.RoleViewer, http.StatusOK)
		var got models.VMMetrics
		if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if got.VMID != id || len(got.CPU.Points) != 1 || got.CPU.Points[0].V != want {
			t.Fatalf("unexpected history for %s: id=%q, CPU=%+v", name, got.VMID, got.CPU.Points)
		}
	}
	checkHistory("kvm-instance/metrics/history", "vm-owner", 25)
	checkHistory(id+"/metrics/history?hv=incus", "container-owner", 75)
}

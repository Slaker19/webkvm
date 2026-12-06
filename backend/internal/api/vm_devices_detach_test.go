package api

import (
	"encoding/json"
	"errors"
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

type detachTestBackend struct {
	compute.Backend
	detachDiskErr            error
	detachNetErr             error
	detachDiskConfigOnlyErr  error
	detachNetConfigOnlyErr   error
	diskConfigOnlyCalls      int
	netConfigOnlyCalls       int
	lastDiskConfigOnlyTarget string
	lastNetConfigOnlyMAC     string
}

func (b *detachTestBackend) DetachDisk(string, string) error {
	return b.detachDiskErr
}

func (b *detachTestBackend) DetachNetworkIface(string, string) error {
	return b.detachNetErr
}

func (b *detachTestBackend) DetachDiskConfigOnly(_ string, target string) error {
	b.diskConfigOnlyCalls++
	b.lastDiskConfigOnlyTarget = target
	return b.detachDiskConfigOnlyErr
}

func (b *detachTestBackend) DetachNetworkIfaceConfigOnly(_ string, mac string) error {
	b.netConfigOnlyCalls++
	b.lastNetConfigOnlyMAC = mac
	return b.detachNetConfigOnlyErr
}

func newDetachTestHandler(t *testing.T, be compute.Backend) *Handler {
	t.Helper()
	al, err := audit.New(filepath.Join(t.TempDir(), "audit.log"))
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	return &Handler{
		compute: be,
		audit:   al,
	}
}

func TestDeleteDiskAndNICReturn409WhenDeviceStillAttached(t *testing.T) {
	be := &detachTestBackend{
		detachDiskErr: compute.ErrDeviceStillAttached,
		detachNetErr:  compute.ErrDeviceStillAttached,
	}
	h := newDetachTestHandler(t, be)

	t.Run("disk", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodDelete, "/api/vms/vm1/disks/vdb", nil)
		ctx := chi.NewRouteContext()
		ctx.URLParams.Add("id", "vm1")
		ctx.URLParams.Add("dev", "vdb")
		req = req.WithContext(contextWithRoute(req, ctx))
		rec := httptest.NewRecorder()

		h.DeleteDisk(rec, req)

		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		msg := strings.ToLower(body["error"])
		if !strings.Contains(msg, "still attached") || !strings.Contains(msg, "not changed") {
			t.Fatalf("unexpected error message: %q", body["error"])
		}
		if !strings.Contains(msg, "reboot") && !strings.Contains(msg, "retry") {
			t.Fatalf("error message should advise reboot or retry: %q", body["error"])
		}
	})

	t.Run("nic", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodDelete, "/api/vms/vm1/networks/52%3A54%3A00%3Aaa%3Abb%3Acc", nil)
		ctx := chi.NewRouteContext()
		ctx.URLParams.Add("id", "vm1")
		ctx.URLParams.Add("mac", "52%3A54%3A00%3Aaa%3Abb%3Acc")
		req = req.WithContext(contextWithRoute(req, ctx))
		rec := httptest.NewRecorder()

		h.DeleteNetIface(rec, req)

		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		msg := strings.ToLower(body["error"])
		if !strings.Contains(msg, "still attached") || !strings.Contains(msg, "not changed") {
			t.Fatalf("unexpected error message: %q", body["error"])
		}
	})

	t.Run("other_error_stays_500", func(t *testing.T) {
		be.detachDiskErr = errors.New("unexpected hypervisor error")
		req := httptest.NewRequest(http.MethodDelete, "/api/vms/vm1/disks/vdb", nil)
		ctx := chi.NewRouteContext()
		ctx.URLParams.Add("id", "vm1")
		ctx.URLParams.Add("dev", "vdb")
		req = req.WithContext(contextWithRoute(req, ctx))
		rec := httptest.NewRecorder()

		h.DeleteDisk(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
	})
}

func TestDetachConfigOnlyRequiresConfirmTrue(t *testing.T) {
	be := &detachTestBackend{}
	h := newDetachTestHandler(t, be)

	cases := []struct {
		name string
		body string
	}{
		{"empty_body", ""},
		{"empty_json", "{}"},
		{"confirm_false", `{"confirm":false}`},
		{"invalid_json", "{not-json"},
	}
	for _, tc := range cases {
		t.Run("disk_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/vms/vm1/disks/vdb/detach-config-only", strings.NewReader(tc.body))
			ctx := chi.NewRouteContext()
			ctx.URLParams.Add("id", "vm1")
			ctx.URLParams.Add("dev", "vdb")
			req = req.WithContext(contextWithRoute(req, ctx))
			rec := httptest.NewRecorder()

			h.DeleteDiskConfigOnly(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if be.diskConfigOnlyCalls != 0 {
				t.Fatalf("backend called %d times without confirm=true", be.diskConfigOnlyCalls)
			}
		})

		t.Run("nic_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/vms/vm1/networks/52%3A54%3A00%3Aaa%3Abb%3Acc/detach-config-only", strings.NewReader(tc.body))
			ctx := chi.NewRouteContext()
			ctx.URLParams.Add("id", "vm1")
			ctx.URLParams.Add("mac", "52%3A54%3A00%3Aaa%3Abb%3Acc")
			req = req.WithContext(contextWithRoute(req, ctx))
			rec := httptest.NewRecorder()

			h.DeleteNetIfaceConfigOnly(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if be.netConfigOnlyCalls != 0 {
				t.Fatalf("backend called %d times without confirm=true", be.netConfigOnlyCalls)
			}
		})
	}
}

func TestDetachConfigOnlyAdminOnlyAnd200WithWarning(t *testing.T) {
	be := &detachTestBackend{}
	h := newDetachTestHandler(t, be)

	r := chi.NewRouter()
	r.Route("/api/vms/{id}", func(r chi.Router) {
		h.mountVMRoutes(r, modeLocal)
	})

	routes := []string{
		"/api/vms/vm1/disks/vdb/detach-config-only",
		"/api/vms/vm1/networks/52%3A54%3A00%3Aaa%3Abb%3Acc/detach-config-only",
	}
	for _, route := range routes {
		for _, role := range []string{models.RoleViewer, models.RoleOperator} {
			req := httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"confirm":true}`))
			req.Header.Set("X-User", "op1")
			req.Header.Set("X-Role", role)
			rec := httptest.NewRecorder()

			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s for role %s: status = %d, want 403: %s", route, role, rec.Code, rec.Body.String())
			}
		}

		req := httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"confirm":true}`))
		req.Header.Set("X-User", "admin")
		req.Header.Set("X-Role", models.RoleAdmin)
		rec := httptest.NewRecorder()

		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s for admin: status = %d, want 200: %s", route, rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if body["warning"] == "" {
			t.Fatalf("expected non-empty warning in 200 response: %s", rec.Body.String())
		}
	}

	if be.diskConfigOnlyCalls != 1 || be.lastDiskConfigOnlyTarget != "vdb" {
		t.Fatalf("unexpected disk config-only calls=%d target=%q", be.diskConfigOnlyCalls, be.lastDiskConfigOnlyTarget)
	}
	if be.netConfigOnlyCalls != 1 || be.lastNetConfigOnlyMAC != "52:54:00:aa:bb:cc" {
		t.Fatalf("unexpected nic config-only calls=%d mac=%q", be.netConfigOnlyCalls, be.lastNetConfigOnlyMAC)
	}
}

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type proxyFakeBackend struct {
	compute.Backend
	vm        models.VM
	attached  []models.AttachProxyRequest
	detached  []string
	attachErr error
	detachErr error
}

func (f *proxyFakeBackend) GetDomain(id string) (models.VM, error) {
	return f.vm, nil
}

func (f *proxyFakeBackend) AttachProxyDevice(id string, req models.AttachProxyRequest) error {
	if f.attachErr != nil {
		return f.attachErr
	}
	f.attached = append(f.attached, req)
	return nil
}

func (f *proxyFakeBackend) DetachProxyDevice(id, name string) error {
	if f.detachErr != nil {
		return f.detachErr
	}
	f.detached = append(f.detached, name)
	return nil
}

func newProxyRouter(be compute.Backend) chi.Router {
	h := &Handler{compute: be}
	r := chi.NewRouter()
	r.Route("/api/vms/{id}", func(r chi.Router) {
		h.mountVMRoutes(r, modeLocal)
	})
	return r
}

func reqWithRole(method, path string, body []byte, role string) *http.Request {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User", "tester")
	req.Header.Set("X-Role", role)
	return req
}

func TestProxyDevicesAPI(t *testing.T) {
	be := &proxyFakeBackend{
		vm: models.VM{
			ID: "ct1",
			ProxyDevices: []models.ProxyDevice{
				{Name: "proxy0", Listen: "tcp:0.0.0.0:8080", Connect: "tcp:127.0.0.1:80", NAT: true},
			},
		},
	}
	r := newProxyRouter(be)

	// List
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodGet, "/api/vms/ct1/proxies", nil, models.RoleViewer))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /proxies status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var list []models.ProxyDevice
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "proxy0" || !list[0].NAT {
		t.Fatalf("GET /proxies = %+v", list)
	}

	// Create valid
	body, _ := json.Marshal(models.AttachProxyRequest{
		Name:    "web",
		Listen:  "tcp:0.0.0.0:8443",
		Connect: "tcp:127.0.0.1:443",
		NAT:     true,
	})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodPost, "/api/vms/ct1/proxies", body, models.RoleOperator))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /proxies status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(be.attached) != 1 || be.attached[0].Name != "web" {
		t.Fatalf("attached = %+v", be.attached)
	}

	// Reject out-of-range port
	badPort, _ := json.Marshal(models.AttachProxyRequest{
		Listen:  "tcp:0.0.0.0:70000",
		Connect: "tcp:127.0.0.1:80",
	})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodPost, "/api/vms/ct1/proxies", badPort, models.RoleOperator))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad port status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}

	// Reject unknown protocol
	badProto, _ := json.Marshal(models.AttachProxyRequest{
		Listen:  "ftp:0.0.0.0:21",
		Connect: "tcp:127.0.0.1:21",
	})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodPost, "/api/vms/ct1/proxies", badProto, models.RoleOperator))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad protocol status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}

	// Delete
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodDelete, "/api/vms/ct1/proxies/proxy0", nil, models.RoleOperator))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /proxies/proxy0 status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(be.detached) != 1 || be.detached[0] != "proxy0" {
		t.Fatalf("detached = %+v", be.detached)
	}

	// Delete missing -> 404
	be.detachErr = compute.ErrDeviceNotFound
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodDelete, "/api/vms/ct1/proxies/missing", nil, models.RoleOperator))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE missing status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}

	// Create on KVM -> 501
	be.attachErr = compute.ErrNotImplemented
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodPost, "/api/vms/ct1/proxies", body, models.RoleOperator))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("KVM POST /proxies status = %d, want 501", rec.Code)
	}

	// Duplicate name -> 409
	be.attachErr = compute.ErrDeviceAlreadyExists
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, reqWithRole(http.MethodPost, "/api/vms/ct1/proxies", body, models.RoleOperator))
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate POST /proxies status = %d, want 409", rec.Code)
	}
}

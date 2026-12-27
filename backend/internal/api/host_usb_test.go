package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/audit"
	"webkvm/internal/compute"
)

type usbHandlerBackend struct {
	compute.Backend
	attachErr error
	detachErr error
}

func (b *usbHandlerBackend) AttachUSBDevice(string, string, string) error { return b.attachErr }
func (b *usbHandlerBackend) DetachUSBDevice(string, string, string) error { return b.detachErr }

func TestUSBHandlerStatusCodes(t *testing.T) {
	log, err := audit.New(filepath.Join(t.TempDir(), "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()

	newHandler := func(b *usbHandlerBackend) http.Handler {
		h := &Handler{compute: b, audit: log}
		m := chi.NewRouter()
		m.Post("/api/vms/{id}/usb", h.AttachUSBDevice)
		m.Delete("/api/vms/{id}/usb/{vendorId}/{productId}", h.DetachUSBDevice)
		return m
	}

	do := func(mux http.Handler, method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	notOnHostErr := errors.New("virError(Code=1, Domain=0, Message='internal error: Did not find USB device ffff:ffff')")
	alreadyErr := errors.New("virError(Code=55, Domain=10, Message='Requested operation is not valid: device is already in the domain configuration')")
	notAttachedErr := errors.New("virError(Code=99, Domain=10, Message='device not found: device not present in domain configuration')")

	m := newHandler(&usbHandlerBackend{})
	if c := do(m, http.MethodPost, "/api/vms/vm1/usb", `{"vendor_id":"0627","product_id":"0001"}`); c != http.StatusOK {
		t.Fatalf("valid attach = %d, want 200", c)
	}
	if c := do(m, http.MethodDelete, "/api/vms/vm1/usb/0X0627/0001", ""); c != http.StatusOK {
		t.Fatalf("valid detach = %d, want 200", c)
	}
	for _, body := range []string{
		`{"vendor_id":"zzzz","product_id":"0001"}`,
		`{"vendor_id":"0627' OR '1'='1","product_id":"0001"}`,
		`{"vendor_id":"12345","product_id":"0001"}`,
		`{"vendor_id":"","product_id":"0001"}`,
	} {
		if c := do(m, http.MethodPost, "/api/vms/vm1/usb", body); c != http.StatusBadRequest {
			t.Fatalf("invalid body %s = %d, want 400", body, c)
		}
	}
	if c := do(m, http.MethodDelete, "/api/vms/vm1/usb/zzzz/0001", ""); c != http.StatusBadRequest {
		t.Fatalf("invalid detach hex = %d, want 400", c)
	}

	m = newHandler(&usbHandlerBackend{attachErr: notOnHostErr})
	if c := do(m, http.MethodPost, "/api/vms/vm1/usb", `{"vendor_id":"ffff","product_id":"ffff"}`); c != http.StatusNotFound {
		t.Fatalf("missing host USB = %d, want 404", c)
	}
	m = newHandler(&usbHandlerBackend{attachErr: alreadyErr})
	if c := do(m, http.MethodPost, "/api/vms/vm1/usb", `{"vendor_id":"0627","product_id":"0001"}`); c != http.StatusConflict {
		t.Fatalf("duplicate USB attach = %d, want 409", c)
	}
	m = newHandler(&usbHandlerBackend{detachErr: notAttachedErr})
	if c := do(m, http.MethodDelete, "/api/vms/vm1/usb/0627/0001", ""); c != http.StatusNotFound {
		t.Fatalf("detach not attached = %d, want 404", c)
	}
}

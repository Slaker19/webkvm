package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type consoleIdentityBackend struct {
	compute.Backend
	vm          models.VM
	owner       string
	onMeta      func()
	passwordFor string
	password    string
	graphicsFor string
}

func (b *consoleIdentityBackend) ListDomains() ([]models.VM, error) {
	return []models.VM{b.vm}, nil
}

func (b *consoleIdentityBackend) GetDomain(id string) (models.VM, error) {
	if id == b.vm.ID || id == b.vm.Name {
		return b.vm, nil
	}
	return models.VM{}, compute.ErrNotFound
}

func (b *consoleIdentityBackend) GetVMMeta(string) (models.VMMeta, error) {
	if b.onMeta != nil {
		b.onMeta()
	}
	return models.VMMeta{OwnerID: b.owner, CiUser: "guest"}, nil
}

func (b *consoleIdentityBackend) SetUserPassword(id, user, password string) error {
	b.passwordFor, b.password = id, password
	return nil
}

func (b *consoleIdentityBackend) GetVNCInfo(id string) (compute.GraphicsInfo, error) {
	b.graphicsFor = id
	return compute.GraphicsInfo{Type: "vnc", Port: 5900}, nil
}

func TestConsoleRoutesUseAuthorizedBackend(t *testing.T) {
	kvm := &consoleIdentityBackend{vm: models.VM{ID: "kvm-uuid", Name: "shared", State: "running"}, owner: "other"}
	incus := &consoleIdentityBackend{vm: models.VM{ID: "shared", Name: "shared", State: "running"}, owner: "operator1"}
	combined := compute.NewCombined(kvm, incus)
	// Model an intervening cache update at exactly the ownership boundary.
	incus.onMeta = func() { _, _ = combined.GetDomain("shared") }
	r, token := liveRouterWithBackend(t, "operator1", models.RoleOperator,
		&models.UserPermissions{CanConsole: boolTrue()}, combined)

	for _, tc := range []struct {
		method, suffix string
	}{
		{http.MethodPost, "/reset-password"},
		{http.MethodGet, "/graphics"},
		{http.MethodGet, "/spice"},
		{http.MethodGet, "/rdp"},
		{http.MethodGet, "/vnc"},
		{http.MethodGet, "/spice-ws"},
		{http.MethodGet, "/serial"},
		{http.MethodPost, "/console-ticket"},
		{http.MethodPost, "/vnc-ticket"},
	} {
		// A fleet listing can populate the colliding ID with Incus.
		if _, err := combined.ListDomains(); err != nil {
			t.Fatal(err)
		}
		path := "/api/vms/shared" + tc.suffix
		if got := liveStatus(t, r, token, tc.method, path); got != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403 for the unowned KVM target", tc.method, path, got)
		}
	}
	if kvm.passwordFor != "" || kvm.graphicsFor != "" {
		t.Fatal("the unowned backend received a protected operation")
	}

	if got := liveStatus(t, r, token, http.MethodGet, "/api/vms/shared/graphics?hv=incus"); got != http.StatusOK {
		t.Fatalf("owned Incus graphics: got %d, want 200", got)
	}
	if incus.graphicsFor != "shared" || kvm.graphicsFor != "" {
		t.Fatalf("graphics went to the wrong target: Incus %q, KVM %q", incus.graphicsFor, kvm.graphicsFor)
	}

	kvm.owner = "operator1"
	kvm.onMeta = func() { _, _ = combined.ListDomains() }
	req := httptest.NewRequest(http.MethodPost, "/api/vms/shared/reset-password?hv=kvm", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	var reset struct{ Password string }
	if err := json.Unmarshal(rr.Body.Bytes(), &reset); err != nil || rr.Code != http.StatusOK {
		t.Fatalf("owned KVM reset failed: HTTP %d, decode error %v", rr.Code, err)
	}
	if kvm.passwordFor != "kvm-uuid" || reset.Password == "" || kvm.password != reset.Password || incus.passwordFor != "" {
		t.Fatal("password reset did not use the authorized canonical target")
	}

	req = httptest.NewRequest(http.MethodPost, "/api/vms/shared/vnc-ticket?hv=incus", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rr = httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	var ticket struct {
		Value string `json:"vnc_ticket"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &ticket); err != nil || rr.Code != http.StatusOK || ticket.Value == "" {
		t.Fatalf("owned Incus ticket failed: HTTP %d, decode error %v", rr.Code, err)
	}
	for _, suffix := range []string{"/vnc", "/spice-ws", "/clipboard"} {
		method := http.MethodGet
		if suffix == "/clipboard" {
			method = http.MethodPost
		}
		req = httptest.NewRequest(method, "/api/vms/shared"+suffix+"?hv=kvm&vt="+ticket.Value, nil)
		rr = httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "ticket_scope") {
			t.Errorf("%s with another backend's ticket: got %d, want 403 ticket_scope", suffix, rr.Code)
		}
	}
}

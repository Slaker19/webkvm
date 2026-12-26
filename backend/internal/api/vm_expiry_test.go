package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"webkvm/internal/models"
)

// lifecycleBackend keeps protection and expiry like the real backends do.
type lifecycleBackend struct {
	aclTemplateBackend
	metaErr  error
	deleted  []string
	revertFn func(b *lifecycleBackend, id string)
}

func (b *lifecycleBackend) GetVMMeta(id string) (models.VMMeta, error) {
	if b.metaErr != nil {
		return models.VMMeta{}, b.metaErr
	}
	return b.aclTemplateBackend.GetVMMeta(id)
}

func (b *lifecycleBackend) UpdateVMMeta(id string, upd models.VMMetaUpdate) (models.VMMeta, error) {
	m, err := b.aclTemplateBackend.UpdateVMMeta(id, upd)
	if err != nil {
		return m, err
	}
	if upd.Protected != nil {
		m.Protected = *upd.Protected
	}
	if upd.ExpiresAt != nil {
		m.ExpiresAt = *upd.ExpiresAt
	}
	b.metas[id] = m
	return m, nil
}

func (b *lifecycleBackend) GetDomain(id string) (models.VM, error) {
	return models.VM{ID: id, Name: id, State: models.VMStateShutoff}, nil
}
func (b *lifecycleBackend) DeleteDomain(id string) error {
	b.deleted = append(b.deleted, id)
	return nil
}
func (b *lifecycleBackend) RevertSnapshot(id, _ string) error {
	b.revertFn(b, id)
	return nil
}

func lifecycleHarness(m models.VMMeta) (*Handler, *lifecycleBackend) {
	b := &lifecycleBackend{aclTemplateBackend: aclTemplateBackend{metas: map[string]models.VMMeta{"vm1": m}}}
	return &Handler{compute: b}, b
}

func deleteVM1(h *Handler) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/api/vms/vm1", nil)
	req.Header.Set("X-User", "root")
	req.Header.Set("X-Role", models.RoleAdmin)
	rec := httptest.NewRecorder()
	h.DeleteVM(rec, withID(req, "vm1"))
	return rec
}

func TestDeleteVMProtected(t *testing.T) {
	h, b := lifecycleHarness(models.VMMeta{Protected: true})
	if rec := deleteVM1(h); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"vm_protected"`) {
		t.Fatalf("protected VM: got %d %s", rec.Code, rec.Body)
	}
	h.remote = &remoteTarget{}
	rec := httptest.NewRecorder()
	h.deleteRemoteVM(rec, withID(httptest.NewRequest(http.MethodDelete, "/", nil), "vm1"), "vm1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("protected remote VM: got %d", rec.Code)
	}
	h.remote = nil

	b.metaErr = errors.New("libvirt went away")
	if rec := deleteVM1(h); rec.Code != http.StatusInternalServerError {
		t.Fatalf("unreadable flag must block the delete, got %d", rec.Code)
	}
	if len(b.deleted) != 0 {
		t.Fatalf("backend delete was called: %v", b.deleted)
	}

	b.metaErr = nil
	if rec := metaUpdate(h, "root", models.RoleAdmin, "vm1", `{"protected":false}`); rec.Code != http.StatusOK {
		t.Fatalf("unprotect: %d %s", rec.Code, rec.Body)
	}
	if rec := deleteVM1(h); rec.Code != http.StatusOK || len(b.deleted) != 1 {
		t.Fatalf("after unprotect: %d %s deleted=%v", rec.Code, rec.Body, b.deleted)
	}
}

func TestLifecycleMetaValidation(t *testing.T) {
	h, b := lifecycleHarness(models.VMMeta{Protected: true})
	// Without a user store a non-admin's permission cannot be verified.
	for _, body := range []string{`{"protected":false}`, `{"expires_at":0}`} {
		if rec := metaUpdate(h, "bob", models.RoleOperator, "vm1", body); rec.Code != http.StatusForbidden {
			t.Errorf("%s as bob: got %d", body, rec.Code)
		}
	}
	now := time.Now()
	for _, at := range []int64{-1, now.Unix() - 1, now.UnixMilli()} {
		if rec := metaUpdate(h, "root", models.RoleAdmin, "vm1", fmt.Sprintf(`{"expires_at":%d}`, at)); rec.Code != http.StatusBadRequest {
			t.Errorf("expires_at %d: got %d", at, rec.Code)
		}
	}
	at := now.Add(time.Hour).Unix()
	if rec := metaUpdate(h, "root", models.RoleAdmin, "vm1", fmt.Sprintf(`{"expires_at":%d}`, at)); rec.Code != http.StatusOK {
		t.Fatalf("valid expiry: %d %s", rec.Code, rec.Body)
	}
	if m := b.metas["vm1"]; m.ExpiresAt != at || !m.Protected {
		t.Fatalf("meta = %+v", m)
	}
	h.remote = &remoteTarget{}
	if rec := metaUpdate(h, "root", models.RoleAdmin, "vm1", fmt.Sprintf(`{"expires_at":%d}`, at)); rec.Code != http.StatusConflict {
		t.Fatalf("remote expiry: got %d", rec.Code)
	}
}

func TestRevertSnapshotKeepsLifecycleMeta(t *testing.T) {
	want := models.VMMeta{Protected: true, ExpiresAt: 4102444800, OwnerID: "root"}
	h, b := lifecycleHarness(want)
	b.revertFn = func(b *lifecycleBackend, id string) { b.metas[id] = models.VMMeta{OwnerID: "root"} }
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set("X-User", "root")
	req.Header.Set("X-Role", models.RoleAdmin)
	rec := httptest.NewRecorder()
	h.RevertSnapshot(rec, withID(req, "vm1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("revert: %d %s", rec.Code, rec.Body)
	}
	if m := b.metas["vm1"]; !m.Protected || m.ExpiresAt != want.ExpiresAt {
		t.Fatalf("revert dropped protection or expiry: %+v", m)
	}
}

func TestCopiesStartUnprotected(t *testing.T) {
	_, b := lifecycleHarness(models.VMMeta{Protected: true, ExpiresAt: 42, Shared: true})
	m, err := b.UpdateVMMeta("vm1", importedMetaUpdate("bob"))
	if err != nil || m.Protected || m.ExpiresAt != 0 || m.Shared || m.OwnerID != "bob" {
		t.Fatalf("copy meta = %+v, err %v", m, err)
	}
}

func TestWorkloadStarterRejectsExpired(t *testing.T) {
	_, users := setupSchedHandler(t, &fakeSchedBackend{}, nil)
	be := &startupBackend{vms: []models.VM{{ID: "a", State: models.VMStateShutoff, ExpiresAt: time.Now().Add(-time.Minute).Unix()}}}
	err := NewWorkloadStarter(be, users).Start("a")
	var policy *startupPolicyError
	if !errors.As(err, &policy) || !strings.Contains(err.Error(), "expired") || be.starts != 0 {
		t.Fatalf("start of an expired VM: err=%v starts=%d", err, be.starts)
	}
	be.vms[0].ExpiresAt = time.Now().Add(time.Hour).Unix()
	if err := NewWorkloadStarter(be, users).Start("a"); err != nil {
		t.Fatalf("start before the expiry: %v", err)
	}
}

func TestVMExpirySweep(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	vm := models.VM{ID: "a", Name: "web", State: models.VMStateRunning, ExpiresAt: now.Add(48 * time.Hour).Unix()}
	ha := false
	var mu sync.Mutex
	var got []string
	log := func(s string) { mu.Lock(); got = append(got, s); mu.Unlock() }
	calls := make(chan struct{}, 8)
	s := &vmExpirySweeper{
		list:      func() ([]models.VM, error) { return []models.VM{vm}, nil },
		shutdown:  func(string) error { log("shutdown"); calls <- struct{}{}; return nil },
		forceOff:  func(string) error { log("force"); calls <- struct{}{}; return nil },
		haManaged: func(models.VM) bool { return ha },
		notify:    func(_, subject, _ string) { log(subject) },
		hostname:  "here",
	}
	step := func(at time.Time, async bool, want ...string) {
		t.Helper()
		mu.Lock()
		got = nil
		mu.Unlock()
		s.sweep(at)
		if async {
			<-calls
		}
		mu.Lock()
		defer mu.Unlock()
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("at %s: got %v, want %v", at.Sub(now), got, want)
		}
	}
	expires := now.Add(48 * time.Hour)
	step(now, false)
	step(now.Add(25*time.Hour), false, "VM web expires soon")
	step(now.Add(26*time.Hour), false) // announced once
	step(expires, true, "VM web expired", "shutdown")
	step(expires.Add(time.Minute), false) // grace period
	step(expires.Add(vmExpiryGrace), true, "force")
	vm.State = models.VMStateShutoff
	step(expires.Add(10*time.Minute), false)
	vm.State = models.VMStateRunning
	ha = true
	step(expires.Add(20*time.Minute), false) // Pacemaker owns it
	ha = false
	vm.Node = "other" // same Incus cluster, another member: no duplicate notice
	step(expires.Add(30*time.Minute), true, "shutdown")
}

func TestWithoutGroupKeepsTheRest(t *testing.T) {
	in := models.VMMeta{OwnerID: "bob", Tags: []string{"t"}, Template: true, Protected: true, ExpiresAt: 9, Groups: []string{"a", "b"}}
	want := in
	want.Groups = []string{"b"}
	if got, changed := withoutGroup(in, "a"); !changed || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v (changed %v), want %+v", got, changed, want)
	}
	if _, changed := withoutGroup(in, "zz"); changed {
		t.Fatal("unknown group must not change anything")
	}
}

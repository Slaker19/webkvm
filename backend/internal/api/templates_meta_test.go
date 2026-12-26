package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/models"

	"github.com/go-chi/chi/v5"
)

// metaRecBackend extends aclTemplateBackend with the calls MakeVMTemplate,
// InstantiateTemplate and RevertSnapshot make, recording every meta
// update and the meta as it stood when cloud-init tried to attach its
// seed.
type metaRecBackend struct {
	aclTemplateBackend
	updates      []models.VMMetaUpdate
	metaAtAttach *models.VMMeta
	revertErr    error
	autostart    map[string]bool
	autostartErr error
}

func (b *metaRecBackend) SetDomainAutostart(id string, on bool) error {
	if b.autostart != nil {
		b.autostart[id] = on
	}
	return b.autostartErr
}

func (b *metaRecBackend) UpdateVMMeta(id string, upd models.VMMetaUpdate) (models.VMMeta, error) {
	b.updates = append(b.updates, upd)
	m, err := b.aclTemplateBackend.UpdateVMMeta(id, upd)
	if err != nil {
		return m, err
	}
	if upd.Tags != nil {
		m.Tags = *upd.Tags
	}
	if upd.Groups != nil {
		m.Groups = *upd.Groups
	}
	b.metas[id] = m
	return m, nil
}

func (b *metaRecBackend) GetDomain(id string) (models.VM, error) {
	return models.VM{ID: id, Name: id, State: models.VMStateShutoff}, nil
}

func (b *metaRecBackend) CloneDomain(id string, req models.CloneVMRequest) (models.VM, error) {
	// A clone inherits the source's metadata verbatim, as libvirt does.
	b.metas["clone-1"] = b.metas[id]
	return models.VM{ID: "clone-1", Name: req.Name}, nil
}

func (b *metaRecBackend) AttachDisk(id string, req models.AttachDiskRequest) error {
	m := b.metas[id]
	b.metaAtAttach = &m
	return errors.New("attach failed")
}

func (b *metaRecBackend) RevertSnapshot(id, sid string) error {
	return b.revertErr
}

func newMetaRecHarness(t *testing.T, metas map[string]models.VMMeta) (*Handler, *metaRecBackend) {
	b := &metaRecBackend{aclTemplateBackend: aclTemplateBackend{metas: metas}}
	return &Handler{compute: b, cfg: &config.Config{DataDir: t.TempDir()}}, b
}

// An imported archive keeps its domain.xml <metadata>, so it can claim
// Shared. The post-import update must always clear it, together with
// setting the owner.
func TestImportedMetaUpdate_ClearsShared(t *testing.T) {
	upd := importedMetaUpdate("bob")
	if upd.Shared == nil || *upd.Shared {
		t.Fatalf("la importación debe forzar shared=false: %+v", upd)
	}
	if upd.OwnerID == nil || *upd.OwnerID != "bob" {
		t.Fatalf("el dueño debe ir en la misma actualización: %+v", upd)
	}
	upd = importedMetaUpdate("")
	if upd.Shared == nil || *upd.Shared || upd.OwnerID != nil {
		t.Fatalf("sin dueño: shared=false y owner intacto: %+v", upd)
	}
}

// A VM that already carries Shared (imported, reverted...) must not
// become a shared template just by being templated.
func TestMakeVMTemplate_ClearsShared(t *testing.T) {
	h, b := newMetaRecHarness(t, map[string]models.VMMeta{
		"vm-bob": {OwnerID: "bob", Shared: true},
	})
	rec := httptest.NewRecorder()
	h.MakeVMTemplate(rec, withID(requestAs("bob", models.RoleOperator), "vm-bob"))
	if rec.Code != http.StatusOK {
		t.Fatalf("MakeVMTemplate devolvió %d: %s", rec.Code, rec.Body.String())
	}
	if m := b.metas["vm-bob"]; !m.Template || m.Shared {
		t.Fatalf("la plantilla debe quedar sin compartir: %+v", m)
	}
}

// The host would start the template at boot, and what it wrote would show up in
// its linked clones.
func TestTemplatesDoNotStartWithTheHost(t *testing.T) {
	h, b := newMetaRecHarness(t, map[string]models.VMMeta{"vm": {}, "tpl": {Template: true}})
	b.autostart = map[string]bool{"vm": true, "tpl": true}

	rec := httptest.NewRecorder()
	h.MakeVMTemplate(rec, withID(requestAs("root", models.RoleAdmin), "vm"))
	if rec.Code != http.StatusOK || b.autostart["vm"] {
		t.Fatalf("make template: %d %s, autostart %v", rec.Code, rec.Body, b.autostart["vm"])
	}

	instantiate := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/templates/tpl/instantiate", strings.NewReader(body))
		req.Header.Set("X-User", "root")
		req.Header.Set("X-Role", models.RoleAdmin)
		rec := httptest.NewRecorder()
		h.InstantiateTemplate(rec, withID(req, "tpl"))
		return rec
	}
	if rec := instantiate(`{"name":"full"}`); rec.Code != http.StatusCreated || !b.autostart["tpl"] {
		t.Fatalf("a full clone does not care: %d %s, autostart %v", rec.Code, rec.Body, b.autostart["tpl"])
	}
	if rec := instantiate(`{"name":"linked","linked":true}`); rec.Code != http.StatusCreated || b.autostart["tpl"] {
		t.Fatalf("a linked one does: %d %s, autostart %v", rec.Code, rec.Body, b.autostart["tpl"])
	}

	b.autostartErr = errors.New("libvirt is not answering")
	rec = httptest.NewRecorder()
	h.MakeVMTemplate(rec, withID(requestAs("root", models.RoleAdmin), "vm"))
	if rec.Code < 400 {
		t.Fatalf("a template that may start by itself was accepted: %d", rec.Code)
	}
}

// Instantiating a shared template: the clone drops the template's tags
// (they would grant the template's tag holders access to bob's VM), and
// is owned by bob before cloud-init runs — so a cloud-init failure
// cannot leave it owned by the template's owner.
func TestInstantiateTemplate_ResetsTagsAndOwnerBeforeCloudInit(t *testing.T) {
	h, b := newMetaRecHarness(t, map[string]models.VMMeta{
		"tpl-shared": {OwnerID: "alice", Template: true, Shared: true, Tags: []string{"prod"}, Groups: []string{"g1"}},
	})
	body := `{"name":"clon-bob","cloud_init":{"user":"ubuntu","password":"S3cret-pass"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/templates/tpl-shared/instantiate", strings.NewReader(body))
	req.Header.Set("X-User", "bob")
	req.Header.Set("X-Role", models.RoleAdmin) // skip quota; ownership is what is under test
	rec := httptest.NewRecorder()
	h.InstantiateTemplate(rec, withID(req, "tpl-shared"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("InstantiateTemplate devolvió %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "cloud-init failed") {
		t.Fatalf("se esperaba el aviso de cloud-init fallido: %s", rec.Body.String())
	}
	if b.metaAtAttach != nil && b.metaAtAttach.OwnerID != "bob" {
		t.Fatalf("al lanzar cloud-init el clon era de %q, no de bob", b.metaAtAttach.OwnerID)
	}
	if len(b.updates) == 0 || b.updates[0].OwnerID == nil || *b.updates[0].OwnerID != "bob" {
		t.Fatalf("el dueño debe fijarse en la primera actualización: %+v", b.updates)
	}
	m := b.metas["clone-1"]
	if m.OwnerID != "bob" || m.Template || m.Shared || len(m.Tags) != 0 || len(m.Groups) != 0 {
		t.Fatalf("el clon no debe heredar dueño/plantilla/compartida/tags/grupos: %+v", m)
	}
}

func TestRevertSnapshotErrors(t *testing.T) {
	testRevertSnapshotError(t, compute.ErrSnapshotAccessPolicy, http.StatusConflict, compute.ErrSnapshotAccessPolicy.Error())
	testRevertSnapshotError(t, errors.New("lookup snapshot: virError(Code=72, Domain=10, Message='Domain snapshot not found: no domain snapshot with matching name 'x'')"), http.StatusNotFound, "snapshot not found")
	testRevertSnapshotError(t, errors.New("refusing snapshot reversion: a disk-only snapshot requires the VM to be shut off"), http.StatusConflict, "shut it off first")
	testRevertSnapshotError(t, errors.New("Invalid target domain state 'disk-snapshot'. Refusing snapshot reversion"), http.StatusConflict, "only full (disk+memory) snapshots can be reverted")
}

func testRevertSnapshotError(t *testing.T, err error, code int, wantSubstr string) {
	t.Helper()
	h, b := newMetaRecHarness(t, map[string]models.VMMeta{"tpl": {OwnerID: "root"}})
	b.revertErr = err
	req := requestAs("root", models.RoleAdmin)
	req.Method = http.MethodPost
	req = withID(req, "tpl")
	chi.RouteContext(req.Context()).URLParams.Add("sid", "s1")
	rec := httptest.NewRecorder()
	h.RevertSnapshot(rec, req)
	if rec.Code != code {
		t.Fatalf("revert returned %d: %s", rec.Code, rec.Body.String())
	}
	if wantSubstr != "" && !strings.Contains(rec.Body.String(), wantSubstr) {
		t.Fatalf("revert body %q does not contain %q", rec.Body.String(), wantSubstr)
	}
	if len(b.updates) != 0 {
		t.Fatalf("revert conflict must not edit live metadata: %+v", b.updates)
	}
}

func TestNormalizeAttachDiskRequest(t *testing.T) {
	req := models.AttachDiskRequest{SizeGB: 5}
	if err := normalizeAttachDiskRequest(&req); err != nil || req.Device != "disk" {
		t.Fatalf("sin device debe ser disk: %v %+v", err, req)
	}
	for _, bad := range []models.AttachDiskRequest{
		{Device: "floppy"},
		{Device: "disk", Bus: "usb3"},
	} {
		if err := normalizeAttachDiskRequest(&bad); err == nil {
			t.Errorf("se esperaba error para %+v", bad)
		}
	}
	ok := models.AttachDiskRequest{Device: "cdrom", Bus: "sata"}
	if err := normalizeAttachDiskRequest(&ok); err != nil {
		t.Errorf("cdrom/sata es válido: %v", err)
	}
}

// Appliance deploy pool defaults: admins keep the historical behaviour
// (empty container pool = Incus profile default), non-admins get the
// resolved container pool so ACL and quota name a real pool.
func TestDeployPoolName(t *testing.T) {
	h, _ := newCreateContainerHarness(t, models.Quota{})
	cases := []struct {
		pool      string
		container bool
		role      string
		want      string
	}{
		{"", true, models.RoleAdmin, ""},
		{"", true, models.RoleOperator, "webkvm-incus"},
		{"", false, models.RoleAdmin, config.DiskPoolName},
		{"", false, models.RoleOperator, config.DiskPoolName},
		{" mine ", true, models.RoleOperator, "mine"},
		{"mine", true, models.RoleAdmin, "mine"},
	}
	for _, c := range cases {
		if got := h.deployPoolName(c.pool, c.container, c.role); got != c.want {
			t.Errorf("deployPoolName(%q, %v, %s) = %q, want %q", c.pool, c.container, c.role, got, c.want)
		}
	}
}

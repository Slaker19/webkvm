package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/teams"
	"webkvm/internal/volumes"
)

// volOwnerBackend implements only what the ownership paths ask for, so a
// missing method panics loudly instead of silently doing nothing.
type volOwnerBackend struct {
	*createContainerBackend
	vm              models.VM
	meta            models.VMMeta
	atts            []models.VolumeAttachment
	attErr          error
	cleanup         []models.DiskVolumeRef
	deleted         []string
	kept            []string
	snapshotVolumes []models.DiskVolumeRef
}

func (b *volOwnerBackend) GetDomain(string) (models.VM, error)     { return b.vm, nil }
func (b *volOwnerBackend) GetVMMeta(string) (models.VMMeta, error) { return b.meta, nil }
func (b *volOwnerBackend) DeleteDomain(string) error               { return nil }
func (b *volOwnerBackend) SnapshotDiskVolumes(string) ([]models.DiskVolumeRef, error) {
	return b.snapshotVolumes, nil
}
func (b *volOwnerBackend) DeleteStorageVolume(_, _ string) error { return nil }
func (b *volOwnerBackend) BackingDependents(_, _ string) ([]string, error) {
	return nil, nil
}
func (b *volOwnerBackend) DeleteVMDiskFiles(refs []models.DiskVolumeRef) ([]string, []string, error) {
	b.cleanup = refs
	if b.deleted != nil || b.kept != nil {
		return b.deleted, b.kept, nil
	}
	var deleted []string
	for _, ref := range refs {
		deleted = append(deleted, ref.Pool+"/"+ref.Name)
	}
	return deleted, nil, nil
}
func (b *volOwnerBackend) FindVolumeAttachments(_, _ string) ([]models.VolumeAttachment, error) {
	return b.atts, b.attErr
}

func volumeStore(t *testing.T, entries map[string]volumes.Owner) *volumes.Store {
	t.Helper()
	st, err := volumes.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for key, o := range entries {
		parts := strings.SplitN(key, "/", 2)
		if len(parts) != 2 {
			t.Fatalf("bad test key %q", key)
		}
		if err := st.Set(parts[0], parts[1], o); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func TestRequireVolumeAccessUsesRegistry(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	if _, err := h.userStore.Create(models.CreateUserRequest{
		Username: "dave", Password: "Str0ng-Pass#2026", Role: models.RoleOperator,
	}); err != nil {
		t.Fatal(err)
	}
	dev := []string{"dev"}
	if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedGroups: &dev}); err != nil {
		t.Fatal(err)
	}
	backend := &volOwnerBackend{createContainerBackend: base}
	h.compute = backend
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"pool/carol.qcow2": {Owner: "carol"},
		"pool/dave.qcow2":  {Owner: "dave"},
		"pool/team.qcow2":  {Groups: []string{"dev"}},
	})

	req := func(user, role string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("X-User", user)
		r.Header.Set("X-Role", role)
		return r
	}
	for _, tc := range []struct {
		name, user, role, vol string
		want                  bool
	}{
		{"owner", "carol", models.RoleOperator, "carol.qcow2", true},
		{"other owner", "carol", models.RoleOperator, "dave.qcow2", false},
		{"matching group", "carol", models.RoleOperator, "team.qcow2", true},
		{"unregistered detached", "carol", models.RoleOperator, "ghost.qcow2", false},
		{"admin is exempt", "carol", models.RoleAdmin, "dave.qcow2", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok, err := h.requireVolumeAccess(req(tc.user, tc.role), "pool", tc.vol)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if ok != tc.want {
				t.Fatalf("requireVolumeAccess = %v, want %v", ok, tc.want)
			}
		})
	}

	// Unregistered but attached to a VM the caller owns keeps working while
	// the ownership migration has not reached that volume yet.
	backend.atts = []models.VolumeAttachment{{VMID: "vm-carol"}}
	backend.meta = models.VMMeta{OwnerID: "carol"}
	if ok, err := h.requireVolumeAccess(req("carol", models.RoleOperator), "pool", "unregistered.qcow2"); err != nil || !ok {
		t.Fatalf("attached fallback = %v/%v, want true", ok, err)
	}
	backend.meta = models.VMMeta{OwnerID: "dave"}
	if ok, _ := h.requireVolumeAccess(req("carol", models.RoleOperator), "pool", "unregistered.qcow2"); ok {
		t.Fatal("a volume attached to another user's VM must be denied")
	}
}

func TestRegisteredVolumeAccessTracksTeamMembership(t *testing.T) {
	h, _ := newCreateContainerHarness(t, models.Quota{})
	dir := t.TempDir()
	var err error
	h.teams, err = teams.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	dev := []string{"dev"}
	if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedGroups: &dev}); err != nil {
		t.Fatal(err)
	}
	h.migrateTeams()
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"pool/shared.qcow2": {Owner: "dave", Groups: dev},
	})
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("X-User", "carol")
	r.Header.Set("X-Role", models.RoleOperator)
	check := func(name string, want bool) {
		t.Run(name, func(t *testing.T) {
			if ok, err := h.requireVolumeAccess(r, "pool", "shared.qcow2"); err != nil || ok != want {
				t.Fatalf("volume access = %v, err = %v; want %v, nil", ok, err, want)
			}
		})
	}
	check("migrated member", true)
	if err := h.teams.Set(teams.Team{Name: "dev"}); err != nil {
		t.Fatal(err)
	}
	check("removed member", false)
	if err := h.teams.Delete("dev"); err != nil {
		t.Fatal(err)
	}
	check("retired team", false)
	h.teams, err = teams.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.migrateTeams()
	check("retired team after reload and migration", false)
	if err := h.teams.Set(teams.Team{Name: "dev", Members: []string{"carol"}}); err != nil {
		t.Fatal(err)
	}
	empty := []string{}
	if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedGroups: &empty}); err != nil {
		t.Fatal(err)
	}
	check("current membership alone", true)
}

func TestCreateVMRejectsForeignExistingDisk(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	allowed := []string{"webkvm-disks"}
	if _, err := h.userStore.Update("carol", models.UpdateUserRequest{AllowedPools: &allowed}); err != nil {
		t.Fatal(err)
	}
	backend := &volOwnerBackend{createContainerBackend: base}
	h.compute = backend
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"webkvm-disks/disk.qcow2": {Owner: "dave", Capacity: 5 << 30},
	})

	rec := postCreateVM(t, h, models.CreateVMRequest{
		Name: "newvm", DiskGB: 1,
		ExistingDiskPool: "webkvm-disks", ExistingDiskName: "disk.qcow2",
	}, "carol", models.RoleOperator)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if len(backend.created) != 0 {
		t.Fatal("VM created with another user's disk")
	}
}

func TestDeleteVMCleanupKeepsForeignVolume(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	backend := &volOwnerBackend{
		createContainerBackend: base,
		vm: models.VM{
			ID: "vm1", Name: "vm1", OwnerID: "carol", State: models.VMStateShutoff,
			Disks: []models.DiskInfo{
				{Device: "disk", Type: "file", Name: "display-backing.qcow2", Pool: "pool", Source: "/p/mine.qcow2"},
				{Device: "disk", Type: "file", Name: "mine.qcow2", Pool: "other", Source: "/other/mine.qcow2"},
				{Device: "disk", Type: "file", Name: "unresolved.qcow2", Source: "/unknown/unresolved.qcow2"},
			},
		},
		meta: models.VMMeta{OwnerID: "carol"},
	}
	h.compute = backend
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"pool/mine.qcow2":  {Owner: "carol"},
		"other/mine.qcow2": {Owner: "dave"},
	})

	req := httptest.NewRequest(http.MethodDelete, "/api/vms/vm1?disks=true", nil)
	req.Header.Set("X-User", "carol")
	req.Header.Set("X-Role", models.RoleOperator)
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("id", "vm1")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx))
	rec := httptest.NewRecorder()
	h.DeleteVM(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	want := models.DiskVolumeRef{Pool: "pool", Name: "mine.qcow2", Source: "/p/mine.qcow2"}
	if len(backend.cleanup) != 1 || backend.cleanup[0] != want {
		t.Fatalf("cleanup = %v, want only %v", backend.cleanup, want)
	}
	for _, path := range []string{"/other/mine.qcow2", "/unknown/unresolved.qcow2"} {
		if !strings.Contains(rec.Body.String(), path) {
			t.Fatalf("disk %s must be reported as kept: %s", path, rec.Body.String())
		}
	}
	if _, ok := h.volumeOwners.Get("other", "mine.qcow2"); !ok {
		t.Fatal("ownership entry for the foreign volume was removed")
	}
	if _, ok := h.volumeOwners.Get("pool", "mine.qcow2"); ok {
		t.Fatal("ownership entry for the deleted volume was not removed")
	}
}

func TestDeleteVMCleansAuthorizedSnapshotVolumes(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	refs := []models.DiskVolumeRef{
		{Pool: "pool", Name: "vm1.one", Source: "/p/vm1.one", Snapshot: true},
		{Pool: "pool", Name: "vm1.two", Source: "/p/vm1.two", Snapshot: true},
	}
	backend := &volOwnerBackend{createContainerBackend: base,
		vm:              models.VM{ID: "vm1", Name: "vm1", State: models.VMStateShutoff},
		snapshotVolumes: refs,
	}
	h.compute = backend
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"pool/vm1.one": {Owner: "carol"},
		"pool/vm1.two": {Owner: "carol"},
	})
	req := httptest.NewRequest(http.MethodDelete, "/api/vms/vm1?disks=true", nil)
	req.Header.Set("X-User", "admin")
	req.Header.Set("X-Role", models.RoleAdmin)
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("id", "vm1")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx))
	rec := httptest.NewRecorder()
	h.DeleteVM(rec, req)
	if rec.Code != http.StatusOK || len(backend.cleanup) != 2 || backend.cleanup[0] != refs[0] || backend.cleanup[1] != refs[1] {
		t.Fatalf("status=%d cleanup=%v body=%s", rec.Code, backend.cleanup, rec.Body.String())
	}
	for _, ref := range refs {
		if _, ok := h.volumeOwners.Get(ref.Pool, ref.Name); ok {
			t.Errorf("owner for %s remains", ref.Name)
		}
	}
}

func TestDeleteVMKeepsOwnershipOfSkippedDisk(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	h.compute = &volOwnerBackend{
		createContainerBackend: base,
		vm: models.VM{ID: "vm1", Name: "vm1", OwnerID: "carol", State: models.VMStateShutoff,
			Disks: []models.DiskInfo{
				{Device: "disk", Type: "file", Name: "alice.qcow2", Pool: "pool", Source: "/p/alice.qcow2"},
				{Device: "disk", Type: "file", Name: "alice.qcow2", Pool: "other", Source: "/other/alice.qcow2"},
			}},
		meta:    models.VMMeta{OwnerID: "carol"},
		deleted: []string{"pool/alice.qcow2"},
		kept:    []string{"/other/alice.qcow2"},
	}
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"pool/alice.qcow2":  {Owner: "alice"},
		"other/alice.qcow2": {Owner: "dave", Groups: []string{"team"}, Capacity: 5 << 30},
	})
	req := httptest.NewRequest(http.MethodDelete, "/api/vms/vm1?disks=true", nil)
	req.Header.Set("X-User", "admin")
	req.Header.Set("X-Role", models.RoleAdmin)
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("id", "vm1")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx))
	rec := httptest.NewRecorder()
	h.DeleteVM(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if o, ok := h.volumeOwners.Get("other", "alice.qcow2"); !ok || o.Owner != "dave" || len(o.Groups) != 1 || o.Groups[0] != "team" || o.Capacity != 5<<30 {
		t.Fatalf("kept ownership = %+v, exists = %v", o, ok)
	}
	if _, ok := h.volumeOwners.Get("pool", "alice.qcow2"); ok {
		t.Fatal("ownership entry for deleted disk survived")
	}
}

type attachVolumeBackend struct {
	*probeMockBackend
	paths    map[string]string
	attached []string
}

func (b *attachVolumeBackend) GetStorageVolume(pool, name string) (models.StorageVolume, error) {
	path, ok := b.paths[pool+"/"+name]
	if !ok {
		return models.StorageVolume{}, compute.ErrVolumeNotFound
	}
	return models.StorageVolume{Pool: pool, Name: name, Path: path}, nil
}

func (b *attachVolumeBackend) AttachDisk(_ string, req models.AttachDiskRequest) error {
	b.attached = append(b.attached, req.Source)
	return nil
}

func TestCreateDiskAuthorizesExactVolume(t *testing.T) {
	h, diskA, _ := setupProbeTest(t)
	outer := filepath.Dir(diskA)
	inner := filepath.Join(outer, "nested")
	if err := os.Mkdir(inner, 0755); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(inner, filepath.Base(diskA))
	if err := os.WriteFile(foreign, []byte("fake-qcow2"), 0644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(outer, "alias.qcow2")
	if err := os.Symlink(diskA, alias); err != nil {
		t.Fatal(err)
	}
	b := &attachVolumeBackend{
		probeMockBackend: h.compute.(*probeMockBackend),
		paths: map[string]string{
			"poolA/alice.qcow2":  diskA,
			"nested/alice.qcow2": foreign,
		},
	}
	h.compute = b
	b.pools = append(b.pools, models.StoragePool{Name: "nested", Path: inner})
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"poolA/alice.qcow2":  {Owner: "alice"},
		"nested/alice.qcow2": {Owner: "bob"},
	})
	call := func(source string, want int) {
		t.Helper()
		before := len(b.attached)
		body, _ := json.Marshal(models.AttachDiskRequest{Source: source, Device: "disk", Force: true})
		req := httptest.NewRequest(http.MethodPost, "/api/vms/vm-alice/disks", bytes.NewReader(body))
		req.Header.Set("X-User", "alice")
		req.Header.Set("X-Role", models.RoleOperator)
		ctx := chi.NewRouteContext()
		ctx.URLParams.Add("id", "vm-alice")
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx))
		rec := httptest.NewRecorder()
		h.CreateDisk(rec, req)
		if rec.Code != want {
			t.Fatalf("status = %d, want %d: %s", rec.Code, want, rec.Body.String())
		}
		if want != http.StatusOK && len(b.attached) != before {
			t.Fatal("attachment reached backend after denial")
		}
	}

	// The outer pool's visibility and ownership cannot authorize its nested pool.
	call(foreign, http.StatusForbidden)
	allowed := []string{"poolA", "nested"}
	if _, err := h.userStore.Update("alice", models.UpdateUserRequest{AllowedPools: &allowed}); err != nil {
		t.Fatal(err)
	}
	// Visibility of the inner pool still does not grant ownership.
	call(foreign, http.StatusForbidden)
	if err := h.volumeOwners.Set("nested", filepath.Base(foreign), volumes.Owner{Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	// The inner pool's identity is also the one used for attachment checks.
	b.attachments["nested/alice.qcow2"] = []models.VolumeAttachment{{VMID: "vm-bob"}}
	call(foreign, http.StatusConflict)
	delete(b.attachments, "nested/alice.qcow2")
	b.paths["nested/alice.qcow2"] = diskA
	call(foreign, http.StatusForbidden)
	b.paths["nested/alice.qcow2"] = foreign
	call(foreign, http.StatusOK)
	call(alias, http.StatusOK)
	if len(b.attached) != 2 || b.attached[0] != foreign || b.attached[1] != diskA {
		t.Fatalf("attached sources = %v, want the verified canonical paths", b.attached)
	}
	b.pools = append(b.pools, models.StoragePool{Name: "duplicate", Path: inner})
	call(foreign, http.StatusForbidden)
}

func TestQuotaUsageReportsStandaloneAndUnassigned(t *testing.T) {
	h, _ := newCreateContainerHarness(t, models.Quota{MaxDiskGB: 20},
		models.VM{ID: "u1", OwnerID: "", VCPUs: 2, RAMMB: 1024, DiskGB: 4},
	)
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"webkvm-disks/up.qcow2": {Owner: "carol", Capacity: 8 << 30},
	})

	resp, err := h.buildQuotaUsage("carol")
	if err != nil {
		t.Fatal(err)
	}
	if resp.DiskGB.Used != 8 {
		t.Fatalf("disk used = %d, want 8 (standalone volume)", resp.DiskGB.Used)
	}
	if len(resp.Pools) != 1 || resp.Pools[0].Pool != "webkvm-disks" || resp.Pools[0].Used != 8 {
		t.Fatalf("pools = %+v, want webkvm-disks=8", resp.Pools)
	}
	if resp.Unassigned.VMs != 1 || resp.Unassigned.Disk != 4 {
		t.Fatalf("unassigned = %+v, want 1 VM / 4 GB", resp.Unassigned)
	}
}

func TestReserveDiskQuotaIsEnforcedAndReleased(t *testing.T) {
	h, _ := newCreateContainerHarness(t, models.Quota{MaxDiskGB: 10})
	h.reservations = newQuotaReservations()

	release, err := h.reserveDiskQuota("carol", map[string]int64{"webkvm-disks": 8})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.checkDiskQuota("carol", map[string]int64{"webkvm-disks": 4}); err == nil {
		t.Fatal("8 GB reserved + 4 GB new must exceed a 10 GB quota")
	}
	release()
	if err := h.checkDiskQuota("carol", map[string]int64{"webkvm-disks": 4}); err != nil {
		t.Fatalf("after release the check must pass: %v", err)
	}
}

func TestReserveDiskQuotaConcurrent(t *testing.T) {
	h, _ := newCreateContainerHarness(t, models.Quota{MaxDiskGB: 10})
	h.reservations = newQuotaReservations()

	var wg sync.WaitGroup
	var ok int32
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := h.reserveDiskQuota("carol", map[string]int64{"webkvm-disks": 8}); err == nil {
				atomic.AddInt32(&ok, 1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if ok != 1 {
		t.Fatalf("successful reservations = %d, want exactly 1", ok)
	}
}

func TestDeleteVolumeRemovesOwnershipEntry(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	h.compute = &volOwnerBackend{createContainerBackend: base}
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"pool/del.qcow2": {Owner: "dave"},
	})

	req := httptest.NewRequest(http.MethodDelete, "/api/storage/volumes/pool/del.qcow2", nil)
	req.Header.Set("X-User", "admin")
	req.Header.Set("X-Role", models.RoleAdmin)
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("pool", "pool")
	ctx.URLParams.Add("name", "del.qcow2")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx))
	rec := httptest.NewRecorder()
	h.DeleteVolume(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := h.volumeOwners.Get("pool", "del.qcow2"); ok {
		t.Fatal("ownership entry survived the volume deletion")
	}
}

func TestStandaloneVolumeCountsAgainstQuotaOnAdd(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{MaxDiskGB: 10})
	h.compute = &volOwnerBackend{createContainerBackend: base}
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"webkvm-disks/uploaded.qcow2": {Owner: "carol", Capacity: 8 << 30},
	})

	if err := h.checkDiskQuota("carol", map[string]int64{"webkvm-disks": 4}); err == nil {
		t.Fatal("8 GB standalone + 4 GB new must exceed a 10 GB quota")
	}
	if err := h.checkDiskQuota("carol", nil); err != nil {
		t.Fatalf("powering on must not be blocked by a standalone volume: %v", err)
	}
}

// A group name that exists as a team is governed by the team. Reading the
// legacy AllowedGroups list directly kept granting access to a group that had
// been deleted, and to a member an administrator had removed.
func TestRequireVolumeAccessFollowsTeamMembership(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	store, err := teams.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.teams = store
	if _, err := h.userStore.Create(models.CreateUserRequest{
		Username: "erin", Password: "Str0ng-Pass#2026", Role: models.RoleOperator,
	}); err != nil {
		t.Fatal(err)
	}
	groups := []string{"retired-grp", "live-team"}
	if _, err := h.userStore.Update("erin", models.UpdateUserRequest{AllowedGroups: &groups}); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(teams.Team{Name: "live-team"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddMember("live-team", "erin"); err != nil {
		t.Fatal(err)
	}
	// Only a name that existed as a team gets retired by Delete, so create
	// it first, exactly like a team that was later removed.
	if err := store.Set(teams.Team{Name: "retired-grp"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("retired-grp"); err != nil {
		t.Fatal(err)
	}

	h.compute = &volOwnerBackend{createContainerBackend: base}
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"pool/live.qcow2":    {Groups: []string{"live-team"}},
		"pool/retired.qcow2": {Groups: []string{"retired-grp"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set("X-User", "erin")
	req.Header.Set("X-Role", models.RoleOperator)

	if ok, err := h.requireVolumeAccess(req, "pool", "live.qcow2"); err != nil || !ok {
		t.Fatalf("team member denied live volume: %v/%v", ok, err)
	}
	if ok, _ := h.requireVolumeAccess(req, "pool", "retired.qcow2"); ok {
		t.Fatal("a deleted team must not keep granting access")
	}
}

func (b *volOwnerBackend) GetPoolPath(pool string) (string, error) {
	for _, disk := range b.vm.Disks {
		if disk.Pool == pool && filepath.IsAbs(disk.Source) {
			return filepath.Dir(disk.Source), nil
		}
	}
	return "", os.ErrNotExist
}

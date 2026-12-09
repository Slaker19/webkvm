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

	"webkvm/internal/models"
	"webkvm/internal/teams"
	"webkvm/internal/volumes"
)

// volOwnerBackend implements only what the ownership paths ask for, so a
// missing method panics loudly instead of silently doing nothing.
type volOwnerBackend struct {
	*createContainerBackend
	vm      models.VM
	meta    models.VMMeta
	atts    []models.VolumeAttachment
	attErr  error
	sweep   []string
	deleted []string
	kept    []string
}

func (b *volOwnerBackend) GetDomain(string) (models.VM, error)     { return b.vm, nil }
func (b *volOwnerBackend) GetVMMeta(string) (models.VMMeta, error) { return b.meta, nil }
func (b *volOwnerBackend) DeleteDomain(string) error               { return nil }
func (b *volOwnerBackend) DeleteStorageVolume(_, _ string) error   { return nil }
func (b *volOwnerBackend) BackingDependents(_, _ string) ([]string, error) {
	return nil, nil
}
func (b *volOwnerBackend) DeleteVMDiskFiles(_ string, names ...string) ([]string, []string, error) {
	b.sweep = append([]string(nil), names...)
	if b.deleted != nil || b.kept != nil {
		return b.deleted, b.kept, nil
	}
	return names, nil, nil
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

func TestDeleteVMSweepKeepsForeignVolume(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	backend := &volOwnerBackend{
		createContainerBackend: base,
		vm: models.VM{
			ID: "vm1", Name: "vm1", OwnerID: "carol", State: models.VMStateShutoff,
			Disks: []models.DiskInfo{
				{Device: "disk", Name: "mine.qcow2", Pool: "pool", Source: "/p/mine.qcow2"},
				{Device: "disk", Name: "foreign.qcow2", Pool: "pool", Source: "/p/foreign.qcow2"},
			},
		},
		meta: models.VMMeta{OwnerID: "carol"},
	}
	h.compute = backend
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"pool/mine.qcow2":    {Owner: "carol"},
		"pool/foreign.qcow2": {Owner: "dave"},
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
	if len(backend.sweep) != 1 || backend.sweep[0] != "mine.qcow2" {
		t.Fatalf("sweep = %v, want only the caller's disk", backend.sweep)
	}
	if !strings.Contains(rec.Body.String(), "foreign.qcow2") {
		t.Fatalf("foreign disk must be reported as kept: %s", rec.Body.String())
	}
	if _, ok := h.volumeOwners.Get("pool", "foreign.qcow2"); !ok {
		t.Fatal("ownership entry for the foreign volume was removed")
	}
	if _, ok := h.volumeOwners.Get("pool", "mine.qcow2"); ok {
		t.Fatal("ownership entry for the deleted volume was not removed")
	}
}

func TestDeleteVMKeepsOwnershipOfSweptDisk(t *testing.T) {
	h, base := newCreateContainerHarness(t, models.Quota{})
	h.compute = &volOwnerBackend{
		createContainerBackend: base,
		vm: models.VM{ID: "vm1", Name: "vm1", OwnerID: "carol", State: models.VMStateShutoff,
			Disks: []models.DiskInfo{
				{Device: "disk", Name: "alice.qcow2", Pool: "pool", Source: "/p/alice.qcow2"},
				{Device: "disk", Name: "dave.qcow2", Pool: "pool", Source: "/p/dave.qcow2"},
			}},
		meta:    models.VMMeta{OwnerID: "carol"},
		deleted: []string{"/p/alice.qcow2"},
		kept:    []string{"/p/dave.qcow2"},
	}
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"pool/alice.qcow2": {Owner: "alice"},
		"pool/dave.qcow2":  {Owner: "dave", Groups: []string{"team"}, Capacity: 5 << 30},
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
	if o, ok := h.volumeOwners.Get("pool", "dave.qcow2"); !ok || o.Owner != "dave" || len(o.Groups) != 1 || o.Groups[0] != "team" || o.Capacity != 5<<30 {
		t.Fatalf("kept ownership = %+v, exists = %v", o, ok)
	}
	if _, ok := h.volumeOwners.Get("pool", "alice.qcow2"); ok {
		t.Fatal("ownership entry for deleted disk survived")
	}
}

func TestCreateDiskRejectsForeignSource(t *testing.T) {
	h, diskA, _ := setupProbeTest(t)
	foreign := filepath.Join(filepath.Dir(diskA), "bob-in-a.qcow2")
	if err := os.WriteFile(foreign, []byte("fake-qcow2"), 0644); err != nil {
		t.Fatal(err)
	}
	h.volumeOwners = volumeStore(t, map[string]volumes.Owner{
		"poolA/bob-in-a.qcow2": {Owner: "bob"},
	})

	body, _ := json.Marshal(models.AttachDiskRequest{Source: foreign, Device: "disk", Pool: "poolA"})
	req := httptest.NewRequest(http.MethodPost, "/api/vms/vm-alice/disks", bytes.NewReader(body))
	req.Header.Set("X-User", "alice")
	req.Header.Set("X-Role", models.RoleOperator)
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("id", "vm-alice")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx))
	rec := httptest.NewRecorder()
	h.CreateDisk(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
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

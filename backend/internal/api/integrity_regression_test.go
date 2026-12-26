package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"webkvm/internal/backupstore"
	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/models"
	"webkvm/internal/volumes"
)

type regressionPool struct {
	compute.Backend
	unreadable bool
	poolType   string
}

func (b *regressionPool) ListStoragePools() ([]models.StoragePool, error) {
	return []models.StoragePool{{Name: "shared", State: "active", Type: b.poolType}}, nil
}
func (b *regressionPool) ListStorageVolumes(string) ([]models.StorageVolume, error) {
	if b.unreadable {
		return nil, errors.New("inventory unavailable")
	}
	return []models.StorageVolume{}, nil
}
func TestRegressionEmptyPool(t *testing.T) {
	v, err := volumes.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = v.Set("shared", "last.qcow2", volumes.Owner{Owner: "trial"}); err != nil {
		t.Fatal(err)
	}
	b := &regressionPool{unreadable: true}
	h := &Handler{volumeOwners: v, compute: b}
	h.migrateVolumeOwnership()
	if _, exists := v.Get("shared", "last.qcow2"); !exists {
		t.Fatal("inventory error removed ownership")
	}
	b.unreadable = false
	b.poolType = "dir"
	h.migrateVolumeOwnership()
	if _, exists := v.Get("shared", "last.qcow2"); !exists {
		t.Fatal("an empty mount point removed ownership")
	}
	b.poolType = "netfs"
	h.migrateVolumeOwnership()
	if _, exists := v.Get("shared", "last.qcow2"); exists {
		t.Fatal("last deleted volume still registered after successful empty scan")
	}
}

type regressionBackend struct {
	compute.Backend
	vms          []models.VM
	inventoryErr error
	netKind      string
	deleted      bool
}

func (b *regressionBackend) ListDomains() ([]models.VM, error) { return b.vms, b.inventoryErr }
func (b *regressionBackend) ListNetworks() ([]models.Network, error) {
	return []models.Network{{Name: verifyNetworkName, Kind: b.netKind}}, nil
}
func (b *regressionBackend) ImportDomain(path, name, pool string, opts compute.ImportOpts) (string, string, []string, error) {
	return "trial", name, nil, nil
}
func (b *regressionBackend) StartDomain(id string) error    { return nil }
func (b *regressionBackend) ForceOffDomain(id string) error { return nil }
func (b *regressionBackend) GetGuestInfo(id string) (compute.GuestInfo, error) {
	return compute.GuestInfo{Hostname: "lab"}, nil
}
func (b *regressionBackend) GetDomain(id string) (models.VM, error) { return models.VM{ID: id}, nil }
func (b *regressionBackend) SnapshotDiskVolumes(string) ([]models.DiskVolumeRef, error) {
	return nil, nil
}
func (b *regressionBackend) DeleteDomain(id string) error {
	b.deleted = true
	return errors.New("fixture: cannot clean up")
}

func TestRegressionIncusOutageRetention(t *testing.T) {
	d := t.TempDir()
	store, err := backupstore.New(d)
	if err != nil {
		t.Fatal(err)
	}
	tgt, err := store.CreateTarget("lab", t.TempDir(), backupstore.TargetLocal, "exclude", []string{"excluded"})
	if err != nil {
		t.Fatal(err)
	}
	primary := &regressionBackend{vms: []models.VM{{ID: "excluded", Hypervisor: "kvm"}}}
	secondary := &regressionBackend{vms: []models.VM{{ID: "sample", Hypervisor: "incus"}}}
	combined := compute.NewCombined(primary, secondary)
	contents := fakeContainerArchive(t)
	exporter := func(_ context.Context, _ models.VM, out io.Writer) (int64, error) {
		n, err := out.Write(contents)
		return int64(n), err
	}
	runner := backupstore.NewRunnerWithConfig(store, d, func() backupstore.BackupConfig { return backupstore.BackupConfig{} }, combined.ListBackupDomains, nil, nil, exporter, slog.New(slog.NewTextHandler(io.Discard, nil)))
	first, err := runner.RunOnce(context.Background(), tgt.ID, "")
	if err != nil || len(first.Files) != 2 || first.Files[0].Kind != "vm" {
		t.Fatalf("invalid first run: %v", err)
	}
	past := time.Now().Add(-time.Hour)
	for _, f := range first.Files {
		if err = os.Chtimes(filepath.Join(tgt.Path, f.Filename), past, past); err != nil {
			t.Fatal(err)
		}
	}
	secondary.inventoryErr = errors.New("fixture: Incus inventory unavailable")
	next, err := runner.RunOnce(context.Background(), tgt.ID, "")
	if err != nil && next.Status == "error" {
		return
	}
	tgt.Retention = backupstore.RetentionPolicy{KeepLast: 1}
	n, err := backupstore.ApplyRetention(store, tgt)
	if err != nil {
		t.Fatal(err)
	}
	_, err = os.Stat(filepath.Join(tgt.Path, first.Files[0].Filename))
	t.Fatalf("Incus unavailable: second job=%s, files=%d, pruned=%d, previous container absent=%t", next.Status, len(next.Files), n, os.IsNotExist(err))
}
func regressionVerify(t *testing.T, b compute.Backend) verifyRecord {
	t.Helper()
	dir := t.TempDir()
	store, err := backupstore.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	tgt := backupstore.Target{ID: "tmp", Type: backupstore.TargetLocal, Path: t.TempDir()}
	name := "webkvm-lab-20260625T120000.000000000Z-deadbe-ct.tar.gz"
	if err = os.WriteFile(filepath.Join(tgt.Path, name), fakeContainerArchive(t), 0600); err != nil {
		t.Fatal(err)
	}
	h := &Handler{compute: b, cfg: &config.Config{DataDir: dir}, backupStore: store}
	return h.runVerifyRestore(context.Background(), tgt, "ct", name)
}
func TestRegressionIncusVerification(t *testing.T) {
	b := &regressionBackend{netKind: "isolated"}
	rec := regressionVerify(t, compute.NewCombined(b, &regressionBackend{netKind: "isolated"}))
	if rec.Outcome != "unsupported" || !strings.Contains(rec.Error, "container backup") {
		t.Fatalf("native Incus verification: %s %s", rec.Outcome, rec.Error)
	}
}
func TestRegressionVerificationCleanup(t *testing.T) {
	b := &regressionBackend{netKind: "isolated"}
	rec := regressionVerify(t, b)
	if !b.deleted {
		t.Fatalf("did not reach cleanup: %s", rec.Error)
	}
	if rec.CleanupError == "" {
		t.Fatalf("DeleteDomain returned an error but outcome=%s and cleanup_error is empty", rec.Outcome)
	}
}
func TestRegressionVerificationNetwork(t *testing.T) {
	h := &Handler{compute: &regressionBackend{netKind: "nat"}}
	if err := h.ensureVerifyNetwork(context.Background()); err == nil {
		t.Fatal("pre-existing NAT network accepted as isolated by name alone")
	}
}

func TestRegressionRelocationOwner(t *testing.T) {
	h, b := newMoveHandler()
	s, err := volumes.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.volumeOwners = s
	const src, dst = "webkvm-disks", "Lexar-Discos"
	for pool, owner := range map[string]string{src: "one", dst: "two"} {
		if err = s.Set(pool, "root.qcow2", volumes.Owner{Owner: owner}); err != nil {
			t.Fatal(err)
		}
	}
	vm := b.vms["stopped-vm"]
	vm.Disks = []models.DiskInfo{{Device: "disk", Pool: src, Name: "root.qcow2", Source: "/src/root.qcow2"}}
	b.vms["stopped-vm"] = vm
	b.relocations = []models.VolumeRelocation{{SourcePool: src, SourceName: "root.qcow2", DestPool: dst, DestName: "root-1.qcow2"}}
	resp := moveVMRequest(h, "stopped-vm", `{"pool":"Lexar-Discos"}`)
	var job models.DownloadJob
	if resp.Code != 202 || json.Unmarshal(resp.Body.Bytes(), &job) != nil {
		t.Fatal("fixture setup failed")
	}
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	limit := time.After(5 * time.Second)
	for {
		select {
		case <-limit:
			t.Fatal("job timeout")
		case <-tick.C:
			j, ok := getJob(job.ID)
			if !ok || j.Status == "running" {
				continue
			}
			if j.Status != "done" {
				t.Fatalf("job failed: %s", j.Status)
			}
			old, _ := s.Get(dst, "root.qcow2")
			moved, _ := s.Get(dst, "root-1.qcow2")
			if old.Owner != "two" || moved.Owner != "one" {
				t.Fatalf("after rename: existing owner=%q (expected two), moved owner=%q (expected one)", old.Owner, moved.Owner)
			}
			return
		}
	}
}

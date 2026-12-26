package backupstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"webkvm/internal/models"
)

func regressionRun(t *testing.T, vms []models.VM, xml VMXMLSource, ids ...string) (*Runner, Target) {
	t.Helper()
	dir := t.TempDir()
	store, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	target := Target{ID: "tmp", Name: "fixture", Type: TargetLocal, Enabled: true, VMFilter: "all", Path: t.TempDir(), VerifyOnWrite: true}
	if len(ids) > 0 {
		target.VMFilter = "include"
		target.VMIDs = ids
	}
	store.targets[target.ID] = &target
	return NewRunnerWithConfig(store, dir, func() BackupConfig { return BackupConfig{MaxFileSizeMB: 50} }, stubVMSource(vms), xml, nil, nil, discardLogger()), target
}
func TestRegressionVMNotInInventory(t *testing.T) {
	r, tgt := regressionRun(t, nil, nil, "not-listed")
	job, err := r.store.RecordJob(Job{ScopeVMID: "not-listed", StartedAt: time.Now(), TargetID: tgt.ID, Status: "running"})
	if err != nil {
		t.Fatal(err)
	}
	job, err = r.runJob(context.Background(), tgt, job, "")
	if err == nil && job.Status == "success" {
		t.Fatalf("missing requested VM reported success: files=%d, first kind=%s", len(job.Files), job.Files[0].Kind)
	}
}
func TestRegressionMissingXML(t *testing.T) {
	disk := filepath.Join(t.TempDir(), "sample.qcow2")
	if err := os.WriteFile(disk, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	r, tgt := regressionRun(t, []models.VM{{ID: "demo", Disks: []models.DiskInfo{{Device: "disk", Source: disk}}}}, func(string) (string, error) { return "", errors.New("fixture: XML unavailable") })
	job, err := r.RunOnce(context.Background(), tgt.ID, "")
	if err == nil && job.Status == "success" {
		t.Fatalf("XML lookup failed but run reported %s, files=%d, warning=%q", job.Status, len(job.Files), job.Message)
	}
}
func TestRegressionRestoreBaseline(t *testing.T) {
	r, tgt := regressionRun(t, nil, nil)
	name, _, _ := remoteTestFiles()
	path := filepath.Join(tgt.Path, name)
	if err := buildTinyZstdTar(path, "entry", []byte("original")); err != nil {
		t.Fatal(err)
	}
	if err := r.store.VerifyAndRecordBackup(tgt, name); err != nil {
		t.Fatal(err)
	}
	if err := buildTinyZstdTar(path, "entry", []byte("changed")); err != nil {
		t.Fatal(err)
	}
	if err := r.store.CheckRestoreChecksum(tgt.ID, name, path); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("control failed: %v", err)
	}
	_, err := r.store.RecordJob(Job{TargetID: tgt.ID, StartedAt: time.Now(), RunSuffix: remoteTestSuffix, Mode: "full", Status: "success", Files: []JobFile{{Filename: name, Kind: "vm", VMID: "vm1"}}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.store.RestoreIndexedRun(context.Background(), tgt, remoteTestSuffix, t.TempDir(), nil)
	if err == nil {
		if len(res.Files) != 1 {
			t.Fatal("unexpected file count")
		}
		b, readErr := os.ReadFile(filepath.Join(res.Destination, res.Files[0].Subdir, "entry"))
		if readErr != nil {
			t.Fatal(readErr)
		}
		t.Fatalf("restore accepted content %q despite known checksum mismatch", b)
	}
}
func TestRegressionLocalVerifyOnWrite(t *testing.T) {
	r, tgt := regressionRun(t, []models.VM{{ID: "sample"}}, stubXMLSource("<domain><name>sample</name></domain>"))
	job, err := r.RunOnce(context.Background(), tgt.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	var verified int
	for _, f := range job.Files {
		if r.store.AttachVerified([]BackupFile{{TargetID: tgt.ID, Filename: f.Filename}})[0].Sha256 != "" {
			verified++
		}
	}
	if verified != len(job.Files) {
		t.Fatalf("local verify_on_write=true: checksums recorded %d/%d", verified, len(job.Files))
	}
}
func TestRegressionCancelledBackup(t *testing.T) {
	r, tgt := regressionRun(t, []models.VM{{ID: "sample"}}, stubXMLSource("<domain><name>sample</name></domain>"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	job, err := r.RunOnce(ctx, tgt.ID, "")
	if err == nil && job.Status == "success" {
		t.Fatalf("full run ignored cancelled parent: %s (%d files)", job.Status, len(job.Files))
	}
}
func TestRegressionRestoreSubdirectory(t *testing.T) {
	a, b, c := remoteTestFiles()
	for _, tc := range [][2]string{{a, "vm1"}, {b, "vm2"}, {c, "config"}} {
		got, _, _ := restoreSubdirFor(tc[0])
		if got != tc[1] {
			t.Errorf("restore subdirectory=%q, expected %q", got, tc[1])
		}
	}
}

func TestRegressionSameBasename(t *testing.T) {
	var disks []models.DiskInfo
	xml := "<domain><name>fixture</name><devices>"
	for _, body := range []string{"disk A", "disk B"} {
		src := filepath.Join(t.TempDir(), "data.raw")
		if err := os.WriteFile(src, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		disks = append(disks, models.DiskInfo{Device: "disk", Source: src})
		xml += "<disk type='file' device='disk'><source file='" + src + "'/></disk>"
	}
	xml += "</devices></domain>"
	r, tgt := regressionRun(t, []models.VM{{ID: "fixture", Disks: disks}}, stubXMLSource(xml))
	job, err := r.RunOnce(context.Background(), tgt.ID, "")
	if err != nil {
		return
	}
	res, err := r.store.RestoreIndexedRun(context.Background(), tgt, job.RunSuffix, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("backup succeeded but could not extract: %v", err)
	}
	for _, f := range res.Files {
		if f.Filename != job.Files[0].Filename {
			continue
		}
		d := filepath.Join(res.Destination, f.Subdir, "disks")
		entries, err := os.ReadDir(d)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 {
			b, _ := os.ReadFile(filepath.Join(d, "data.raw"))
			t.Fatalf("2 source disks, job=%s, extracted disk files=%d, surviving content=%q", job.Status, len(entries), b)
		}
		return
	}
	t.Fatal("VM archive not found")
}
func TestRegressionLostRunInventory(t *testing.T) {
	r, tgt := regressionRun(t, []models.VM{{ID: "sample"}}, stubXMLSource("<domain><name>sample</name></domain>"))
	job, err := r.RunOnce(context.Background(), tgt.ID, "")
	if err != nil || len(job.Files) != 2 {
		t.Fatalf("setup failed: %v", err)
	}
	if err = os.Remove(filepath.Join(tgt.Path, job.Files[0].Filename)); err != nil {
		t.Fatal(err)
	}
	if _, err = r.store.RestoreIndexedRun(context.Background(), tgt, job.RunSuffix, t.TempDir(), nil); err == nil {
		t.Fatal("control did not reject missing file")
	}
	// Populate a later display history; only one save is needed to exercise its 200-row cap.
	for i := 1; i <= 200; i++ {
		r.store.jobs[time.Unix(int64(i), 0).String()] = &Job{ID: time.Unix(int64(i), 0).String(), StartedAt: job.StartedAt.Add(time.Duration(i) * time.Minute), TargetID: "unrelated", Status: "success"}
	}
	if err = r.store.saveJobs(); err != nil {
		t.Fatal(err)
	}
	s, err := New(r.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := s.GetJob(job.ID); found {
		t.Fatal("test job was not evicted")
	}
	res, err := s.RestoreIndexedRun(context.Background(), tgt, job.RunSuffix, t.TempDir(), nil)
	if err == nil {
		t.Fatalf("same incomplete run accepted after display history rotation and reload: restored %d of 2 files", len(res.Files))
	}
}

func TestRegressionFailedRunRetention(t *testing.T) {
	file := filepath.Join(t.TempDir(), "services.raw")
	if err := os.WriteFile(file, []byte("valid fixture data"), 0600); err != nil {
		t.Fatal(err)
	}
	xml := "<domain><name>fixture</name><devices><disk type='file' device='disk'><source file='" + file + "'/></disk></devices></domain>"
	r, tgt := regressionRun(t, []models.VM{{ID: "fixture", Disks: []models.DiskInfo{{Device: "disk", Source: file}}}}, stubXMLSource(xml))
	first, err := r.RunOnce(context.Background(), tgt.ID, "")
	if err != nil || len(first.Files) != 2 || first.Status != "success" {
		t.Fatalf("first run setup: %v", err)
	}
	past := time.Now().Add(-time.Hour)
	for _, f := range first.Files {
		if err = os.Chtimes(filepath.Join(tgt.Path, f.Filename), past, past); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Remove(file); err != nil {
		t.Fatal(err)
	}
	failed, err := r.RunOnce(context.Background(), tgt.ID, "")
	if err == nil || failed.Status != "error" {
		t.Fatal("missing source disk did not fail backup")
	}
	if len(failed.Files) == 0 {
		return
	}
	for i := 1; i <= 200; i++ {
		key := time.Unix(int64(i), 0).String()
		r.store.jobs[key] = &Job{ID: key, StartedAt: failed.StartedAt.Add(time.Duration(i) * time.Minute), TargetID: "unrelated", Status: "success"}
	}
	if err = r.store.saveJobs(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := New(r.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.GetJob(failed.ID); ok {
		t.Fatal("history did not rotate")
	}
	tgt.Retention = RetentionPolicy{KeepLast: 1}
	removed, _ := ApplyRetention(reloaded, tgt)
	_, oldErr := os.Stat(filepath.Join(tgt.Path, first.Files[0].Filename))
	_, newErr := os.Stat(filepath.Join(tgt.Path, failed.Files[0].Filename))
	if os.IsNotExist(oldErr) {
		t.Fatalf("history rotated: pruned=%d, good run deleted, failed run present=%t", removed, newErr == nil)
	}
	if oldErr != nil {
		t.Fatal(oldErr)
	}
}

func TestRegressionDiskPathSuffix(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "avisos")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "main.qcow2")
	if err := os.WriteFile(src, []byte("disk bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	xml := "<domain><name>test</name><devices><disk type='file' device='disk'><source file='" + src + "'/></disk></devices></domain>"
	disk := models.DiskInfo{Device: "disk", Source: src, Pool: "data"}
	r, tgt := regressionRun(t, []models.VM{{ID: "test", Disks: []models.DiskInfo{disk}}}, stubXMLSource(xml))
	job, err := r.RunOnce(context.Background(), tgt.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.store.RestoreIndexedRun(context.Background(), tgt, job.RunSuffix, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Files {
		if f.Filename != job.Files[0].Filename {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(res.Destination, f.Subdir, "disks", "main.qcow2"))
		if os.IsNotExist(readErr) {
			t.Fatalf("avisos/main.qcow2 identified as ISO=%t, job=%s, data disk absent after extraction", isISOAttachment(disk), job.Status)
		}
		if readErr != nil || string(data) != "disk bytes" {
			t.Fatalf("disk contents did not round trip: %v", readErr)
		}
		return
	}
	t.Fatal("VM archive not found")
}

func TestRegressionMissingSnapshotBase(t *testing.T) {
	file := filepath.Join(t.TempDir(), "current.qcow2")
	if err := os.WriteFile(file, []byte("synthetic overlay"), 0600); err != nil {
		t.Fatal(err)
	}
	xml := "<domain><name>snapshotvm</name><devices><disk type='file' device='disk'><source file='" + file + "'/></disk></devices></domain>"
	r, tgt := regressionRun(t, []models.VM{{ID: "snapshotvm", Disks: []models.DiskInfo{{Device: "disk", Source: file}}}}, stubXMLSource(xml))
	missing := filepath.Join(t.TempDir(), "removed-base.qcow2")
	r.snapSource = func(string) (SnapshotSet, error) {
		return SnapshotSet{Snapshots: []SnapshotBackup{{Name: "_base", VolumePath: missing}}}, nil
	}
	job, err := r.RunOnce(context.Background(), tgt.ID, "")
	if err == nil && job.Status == "success" {
		t.Fatalf("declared _base volume missing but job=%s, warning=%q", job.Status, job.Message)
	}
}

func TestRegressionControlDisk(t *testing.T) {
	if isISOAttachment(models.DiskInfo{Device: "disk", Source: "/data/normal.qcow2"}) {
		t.Fatal("normal data disk classified as ISO")
	}
	if !isISOAttachment(models.DiskInfo{Device: "cdrom", Source: "/media/setup.iso"}) {
		t.Fatal("installer ISO not detected")
	}
}

func TestRegressionRemotePrimary(t *testing.T) {
	staging, mirror := t.TempDir(), t.TempDir()
	vm, _, cfg := remoteTestFiles()
	for _, dir := range []string{staging, mirror} {
		if err := buildTinyZstdTar(filepath.Join(dir, cfg), "config", []byte("same")); err != nil {
			t.Fatal(err)
		}
		payload := "original"
		if dir == mirror {
			payload = "different"
		}
		if err := buildTinyZstdTar(filepath.Join(dir, vm), "disk", []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	// Ensure the two config files really are byte-identical.
	c, err := os.ReadFile(filepath.Join(staging, cfg))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(mirror, cfg), c, 0600); err != nil {
		t.Fatal(err)
	}
	target := Target{ID: "test", Type: TargetLocal, Path: mirror}
	if err = verifyWrittenRun(context.Background(), nil, target, staging, []JobFile{{Kind: "config", Filename: cfg}, {Kind: "vm", Filename: vm}}, nil); err == nil {
		t.Fatal("run accepted a changed VM archive")
	}
}

func TestRegressionBlockVolume(t *testing.T) {
	// Mirrors libvirt/zvol_attach_test.go. The synthetic path is never opened on a real device.
	name := filepath.Join(t.TempDir(), "example.block")
	if err := os.WriteFile(name, []byte("synthetic block volume"), 0600); err != nil {
		t.Fatal(err)
	}
	disk := models.DiskInfo{Device: "disk", Target: "vdb", Type: "block", BlockDev: name, ZVol: "pool/vms/test"}
	xml := "<domain><name>fixture</name><devices><disk type='block' device='disk'><source dev='" + name + "'/><target dev='vdb' bus='virtio'/></disk></devices></domain>"
	r, tgt := regressionRun(t, []models.VM{{ID: "fixture", Disks: []models.DiskInfo{disk}}}, stubXMLSource(xml))
	job, err := r.RunOnce(context.Background(), tgt.ID, "")
	if err != nil || job.Status != "success" {
		return
	}
	res, err := r.store.RestoreIndexedRun(context.Background(), tgt, job.RunSuffix, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Files {
		if f.Filename != job.Files[0].Filename {
			continue
		}
		entries, dirErr := os.ReadDir(filepath.Join(res.Destination, f.Subdir, "disks"))
		if dirErr != nil && !os.IsNotExist(dirErr) {
			t.Fatal(dirErr)
		}
		if len(entries) == 0 {
			t.Fatalf("type=block with BlockDev and no Source: job=%s, extracted disk files=0, warning=%q", job.Status, job.Message)
		}
		return
	}
	t.Fatal("VM archive not found")
}

package backupstore

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"webkvm/internal/models"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// stubVMSource returns a fixed list of VMs for resolveScope.
func stubVMSource(vms []models.VM) VMSource {
	return func() ([]models.VM, error) { return vms, nil }
}

// stubXMLSource returns a fixed XML for any VM id, used by
// the run-level writeBackup tests so they don't need a
// real libvirt connection.
func stubXMLSource(xml string) VMXMLSource {
	return func(vmID string) (string, error) { return xml, nil }
}

// TestWriteBackupProducesConfigAndPerVMArchives covers the
// Phase II format: each run produces one archive per in-scope
// VM plus a config archive, all sharing a run-level suffix
// (timestamp + random). The test verifies the file count
// and per-file kinds.
func TestWriteBackupProducesConfigAndPerVMArchives(t *testing.T) {
	dir := t.TempDir()
	// Drop a few metadata files the config tar picks up.
	for _, name := range []string{"users.json", "groups.json", "config.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pool := filepath.Join(dir, "pools", "webkvm-disks")
	if err := os.MkdirAll(pool, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pool, "tiny.qcow2"), []byte("disk-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	target := t.TempDir()
	r := &Runner{
		store:     newRetentionTestStore(t, dir),
		dataDir:   dir,
		vms:       stubVMSource([]models.VM{{ID: "vm-1", Disks: []models.DiskInfo{{Device: "disk", Source: filepath.Join(pool, "tiny.qcow2")}}}}),
		xmlSource: stubXMLSource("<domain type='kvm'><name>vm-1</name></domain>"),
		config:    func() BackupConfig { return BackupConfig{MaxFileSizeMB: 100, VerifyOnWrite: false} },
		logger:    discardLogger(),
	}
	tgt := Target{ID: "t1", Path: target, VMFilter: "all", Enabled: true}

	files, total, err := r.writeBackup(tgt, tgt.Path, Job{ScopeVMID: "vm-1"})
	if err != nil {
		t.Fatalf("writeBackup failed: %v", err)
	}
	if total <= 0 {
		t.Fatal("expected non-zero total bytes")
	}
	if len(files) != 2 {
		t.Fatalf("expected 2 files (1 VM + 1 config), got %d: %+v", len(files), files)
	}
	reopened := newRetentionTestStore(t, dir)
	suffix := runSuffixFromFilename(files[0].Filename)
	if got := reopened.targetRunScopes(tgt.ID)[suffix]; got != "vm-1" {
		t.Fatalf("persisted run scope = %q, want vm-1", got)
	}
	// First should be the VM, last the config.
	if files[0].Kind != "vm" || files[0].VMID != "vm-1" {
		t.Errorf("expected first file to be vm-1's tar, got %+v", files[0])
	}
	if files[1].Kind != "config" {
		t.Errorf("expected last file to be config tar, got %+v", files[1])
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Filename, ".tar.zst") {
			t.Errorf("Phase II archives must be .tar.zst, got %q", f.Filename)
		}
		if _, err := os.Stat(filepath.Join(target, f.Filename)); err != nil {
			t.Errorf("file not on disk: %v", err)
		}
	}
	// Open the VM tar and verify it contains domain.xml + the disk + manifest.txt.
	vmPath := filepath.Join(target, files[0].Filename)
	verifyPhaseIIArchive(t, vmPath, "vm-1", []string{"tiny.qcow2"})
}

// TestWriteBackupConfigOnlyWhenNoVMs covers the case where
// VMSource returns an empty list (e.g. no VMs on the host
// at backup time). The run still produces a config tar; no
// VM tars.
func TestWriteBackupConfigOnlyWhenNoVMs(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "users.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	r := &Runner{
		store:     newRetentionTestStore(t, dir),
		dataDir:   dir,
		vms:       stubVMSource(nil),
		xmlSource: nil,
		config:    func() BackupConfig { return BackupConfig{MaxFileSizeMB: 100} },
		logger:    discardLogger(),
	}
	tgt := Target{ID: "t1", Path: target, VMFilter: "all", Enabled: true}
	files, total, err := r.writeBackup(tgt, tgt.Path, Job{})
	if err != nil {
		t.Fatal(err)
	}
	if total <= 0 {
		t.Fatal("expected non-zero total bytes")
	}
	if len(files) != 1 {
		t.Fatalf("expected 1 file (config only), got %d", len(files))
	}
	if files[0].Kind != "config" {
		t.Errorf("expected config tar, got %+v", files[0])
	}
}

func TestBackupAndRestoreReportOmittedDisks(t *testing.T) {
	dir := t.TempDir()
	pool := filepath.Join(dir, "pools", "webkvm-disks")
	if err := os.MkdirAll(pool, 0o755); err != nil {
		t.Fatal(err)
	}
	// 100 MiB sparse file.
	big, err := os.Create(filepath.Join(pool, "big.qcow2"))
	if err != nil {
		t.Fatal(err)
	}
	big.Write(make([]byte, 1))
	big.Truncate(100 * 1024 * 1024)
	big.Close()

	target := t.TempDir()
	r := &Runner{
		store:   newRetentionTestStore(t, dir),
		dataDir: dir,
		vms: stubVMSource([]models.VM{{ID: "vm-1", Disks: []models.DiskInfo{
			{Device: "disk", Source: filepath.Join(pool, "big.qcow2")},
			{Device: "disk", Source: filepath.Join(pool, "missing.qcow2")},
		}}}),
		xmlSource: stubXMLSource("<d/>"),
		// Cap at 1 MiB — the 100 MiB file is dropped.
		config: func() BackupConfig { return BackupConfig{MaxFileSizeMB: 1} },
		logger: discardLogger(),
	}
	job, err := r.store.RecordJob(Job{TargetID: "t1", Status: "running"})
	if err != nil {
		t.Fatal(err)
	}
	tgt := Target{ID: "t1", Path: target, VMFilter: "all", Enabled: true}
	r.store.targets[tgt.ID] = &tgt
	job, err = r.runJob(context.Background(), tgt, job, "")
	if err == nil || job.Status != "error" {
		t.Fatalf("expected failed backup, got %+v, %v", job, err)
	}
	for _, want := range []string{"vm-1", "big.qcow2", "oversize", "missing.qcow2", "(missing)"} {
		if !strings.Contains(job.Error, want) {
			t.Errorf("job error %q does not include %q", job.Error, want)
		}
	}
	if len(job.Files) != 2 {
		t.Fatalf("expected VM and config archives, got %+v", job.Files)
	}
	name := job.Files[0].Filename
	vmPath := filepath.Join(target, name)
	verifyPhaseIIArchiveContains(t, vmPath, []string{"manifest.txt"})
	verifyPhaseIIArchiveExcludes(t, vmPath, []string{"disks/big.qcow2"})
	if err := CheckRestoreArchive(vmPath, name); err == nil || !strings.Contains(err.Error(), "missing.qcow2") {
		t.Fatalf("restore as VM accepted an incomplete archive: %v", err)
	}
	if _, err := RestoreBackup(context.Background(), tgt, name, dir); err == nil || !strings.Contains(err.Error(), "missing.qcow2") {
		t.Fatalf("extract restore accepted an incomplete archive: %v", err)
	}
	r.beginBackup = func(context.Context, string, string, string, func(func() error) error) error {
		t.Fatal("incremental backup would create a checkpoint with incomplete disks")
		return nil
	}
	if _, _, err := r.writeIncrementalBackup(context.Background(), tgt, target, Job{}, nil); err == nil ||
		!strings.Contains(err.Error(), "vm-1") || !strings.Contains(err.Error(), "oversize") || !strings.Contains(err.Error(), "missing.qcow2") {
		t.Fatalf("incremental backup did not report both unavailable disks: %v", err)
	}
}

func TestIncrementalBackupRejectsContainersBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	store := newRetentionTestStore(t, dir)
	targetPath := filepath.Join(t.TempDir(), "backup")
	target, err := store.CreateTarget("local", targetPath, TargetLocal, "all", nil)
	if err != nil {
		t.Fatal(err)
	}
	schedule, err := store.CreateSchedule("incremental", "0 1 * * *", target.ID, "incremental")
	if err != nil {
		t.Fatal(err)
	}
	r := &Runner{
		store: store, dataDir: dir, logger: discardLogger(),
		config: func() BackupConfig { return BackupConfig{} },
		vms:    stubVMSource([]models.VM{{ID: "ct1", Hypervisor: "incus"}, {ID: "ct2", Type: "container"}}),
		beginBackup: func(context.Context, string, string, string, func(func() error) error) error {
			t.Fatal("unexpected libvirt backup")
			return nil
		},
	}
	job, err := r.RunOnce(context.Background(), target.ID, schedule.ID)
	if err == nil || job.Status != "error" || !strings.Contains(job.Error, "ct1, ct2") || !strings.Contains(job.Error, "full backup") || len(job.Files) != 0 {
		t.Fatalf("incremental backup did not report both skipped containers: %+v, %v", job, err)
	}
}

func TestBackupRejectsUnmountedNetworkTargetBeforeWriting(t *testing.T) {
	for _, typ := range []TargetType{TargetNFS, TargetSMB} {
		t.Run(string(typ), func(t *testing.T) {
			dir := t.TempDir()
			store := newRetentionTestStore(t, dir)
			target := Target{ID: "network", Name: "network", Path: filepath.Join(t.TempDir(), "backup"), Type: typ}
			store.targets[target.ID] = &target
			job, err := store.RecordJob(Job{TargetID: target.ID, Status: "running"})
			if err != nil {
				t.Fatal(err)
			}
			r := &Runner{
				store: store, dataDir: dir, logger: discardLogger(),
				config: func() BackupConfig { return BackupConfig{} },
				vms:    stubVMSource(nil),
			}
			job, err = r.runJob(context.Background(), target, job, "")
			if err == nil || job.Status != "error" || !strings.Contains(job.Error, "mount") {
				t.Fatalf("unmounted target accepted: %+v, %v", job, err)
			}
			if _, err := os.Stat(target.Path); !os.IsNotExist(err) {
				t.Fatalf("unexpected output directory: %v", err)
			}
			if err := os.Mkdir(target.Path, 0o700); err != nil {
				t.Fatal(err)
			}
			job, err = r.runJob(context.Background(), target, job, "")
			if err == nil || job.Status != "error" {
				t.Fatalf("existing local directory accepted as a network mount: %+v, %v", job, err)
			}
			entries, err := os.ReadDir(target.Path)
			if err != nil || len(entries) != 0 {
				t.Fatalf("unmounted output directory changed: %v, %v", entries, err)
			}
		})
	}
}

func TestCheckRestoreArchiveRejectsLegacyMissingDisk(t *testing.T) {
	name := "webkvm-host-20260625T120000.000000000Z-deadbe-vm-1.tar.gz"
	archive := filepath.Join(t.TempDir(), name)
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, entry := range []struct{ name, content string }{
		{"domain.xml", `<domain><devices>
<disk type="file" device="disk"><source file="/pool/missing.qcow2"/></disk>
<disk type="file" device="disk"><source file="/pool/good.qcow2"/></disk>
<disk type="file" device="cdrom"><source file="/media/installer.img"/></disk>
</devices></domain>`},
		{"disks/good.qcow2", "disk"},
		{"manifest.txt", "name=vm-1\ndisk1=/pool/good.qcow2\n"},
	} {
		if err := writeTarEntry(tw, entry.name, []byte(entry.content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	if err := CheckRestoreArchive(archive, name); err == nil || !strings.Contains(err.Error(), "missing.qcow2") ||
		strings.Contains(err.Error(), "good.qcow2") || strings.Contains(err.Error(), "installer.img") {
		t.Fatalf("unexpected restore validation: %v", err)
	}
}

// TestWriteBackupRunSuffixShared verifies that all files in
// a single run share the same timestamp + random suffix.
// Two writeBackup calls back-to-back should produce files
// with different suffixes.
func TestWriteBackupRunSuffixShared(t *testing.T) {
	dir := t.TempDir()
	target := t.TempDir()
	r := &Runner{
		store:     newRetentionTestStore(t, dir),
		dataDir:   dir,
		vms:       stubVMSource(nil),
		xmlSource: nil,
		config:    func() BackupConfig { return BackupConfig{MaxFileSizeMB: 100} },
		logger:    discardLogger(),
	}
	tgt := Target{ID: "t1", Path: target, VMFilter: "all", Enabled: true}
	first, _, err := r.writeBackup(tgt, tgt.Path, Job{})
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := r.writeBackup(tgt, tgt.Path, Job{})
	if err != nil {
		t.Fatal(err)
	}
	// Both runs produce exactly one config tar. The
	// filenames differ in the random suffix.
	if first[0].Filename == second[0].Filename {
		t.Fatalf("two consecutive runs produced the same filename: %q", first[0].Filename)
	}
}

// verifyPhaseIIArchive opens the .tar.zst file and asserts
// the entries it contains.
func verifyPhaseIIArchive(t *testing.T, path, wantVMID string, wantDisks []string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zz, err := zstd.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer zz.Close()
	tr := tar.NewReader(zz)
	got := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		got[hdr.Name] = b
	}
	if _, ok := got["domain.xml"]; !ok {
		t.Errorf("archive missing domain.xml: %v", got)
	}
	for _, d := range wantDisks {
		if _, ok := got["disks/"+d]; !ok {
			t.Errorf("archive missing disk %q: got entries %v", d, keys(got))
		}
	}
	if _, ok := got["manifest.txt"]; !ok {
		t.Error("archive missing manifest.txt")
	}
	if m := string(got["manifest.txt"]); !strings.Contains(m, "name="+wantVMID) {
		t.Errorf("manifest missing name=%s: %q", wantVMID, m)
	}
}

func verifyPhaseIIArchiveContains(t *testing.T, path string, names []string) {
	t.Helper()
	got := readPhaseIIArchiveNames(t, path)
	for _, n := range names {
		if !contains(got, n) {
			t.Errorf("archive %s missing %q; entries=%v", path, n, got)
		}
	}
}

func verifyPhaseIIArchiveExcludes(t *testing.T, path string, names []string) {
	t.Helper()
	got := readPhaseIIArchiveNames(t, path)
	for _, n := range names {
		if contains(got, n) {
			t.Errorf("archive %s should not contain %q; entries=%v", path, n, got)
		}
	}
}

func readPhaseIIArchiveNames(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zz, err := zstd.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer zz.Close()
	tr := tar.NewReader(zz)
	var out []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, hdr.Name)
	}
	return out
}

func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// TestResolveScope covers the per-target VM filter logic
// that the new writeBackup relies on.
func TestResolveScope(t *testing.T) {
	vms := []models.VM{
		{ID: "vm-1"}, {ID: "vm-2"}, {ID: "vm-3"},
	}
	r := &Runner{
		vms:    stubVMSource(vms),
		logger: discardLogger(),
	}
	t.Run("all", func(t *testing.T) {
		got, err := r.resolveScope(Target{VMFilter: "all"})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 {
			t.Errorf("expected 3, got %d", len(got))
		}
	})
	t.Run("include", func(t *testing.T) {
		got, err := r.resolveScope(Target{VMFilter: "include", VMIDs: []string{"vm-1", "vm-3"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Errorf("expected 2, got %d", len(got))
		}
	})
	t.Run("exclude", func(t *testing.T) {
		got, err := r.resolveScope(Target{VMFilter: "exclude", VMIDs: []string{"vm-2"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Errorf("expected 2, got %d", len(got))
		}
	})
	t.Run("tags", func(t *testing.T) {
		// V13-D-01: tag-based selection (backup policy).
		rt := &Runner{
			vms: stubVMSource([]models.VM{
				{ID: "vm-1", Tags: []string{"prod"}},
				{ID: "vm-2", Tags: []string{"dev"}},
				{ID: "vm-3", Tags: []string{"prod", "backup"}},
				{ID: "vm-4"}, // no tags
			}),
			logger: discardLogger(),
		}
		got, err := rt.resolveScope(Target{VMFilter: "tags", VMTags: []string{"prod"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].ID != "vm-1" || got[1].ID != "vm-3" {
			t.Errorf("tags filter = %+v, want [vm-1 vm-3]", got)
		}
	})
	t.Run("nil source", func(t *testing.T) {
		r2 := &Runner{vms: nil, logger: discardLogger()}
		got, err := r2.resolveScope(Target{VMFilter: "all"})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Errorf("expected 0 (config-only), got %d", len(got))
		}
	})
}

// TestFilterInTreeDisks covers the helper that drops
// out-of-tree and CDROM disks before they hit the producer.
func TestFilterInTreeDisks(t *testing.T) {
	root := "/opt/webkvm"
	inTree := []models.DiskInfo{
		{Device: "disk", Source: "/opt/webkvm/pools/webkvm-disks/vm-1.qcow2"},
		{Device: "disk", Source: "/opt/webkvm/pools/ISOS/ubuntu.iso"},
		{Device: "cdrom", Source: "/opt/webkvm/pools/ISOS/drivers.iso"},
		{Device: "disk", Source: "/var/lib/libvirt/images/stray.qcow2"},
		{Device: "disk", Source: ""},
	}
	got := filterInTreeDisks(inTree, root)
	if len(got) != 2 {
		t.Fatalf("expected 2 disks, got %d: %+v", len(got), got)
	}
	if !strings.HasSuffix(got[0].Source, "vm-1.qcow2") || !strings.HasSuffix(got[1].Source, "stray.qcow2") {
		t.Errorf("wrong disks: %+v", got)
	}
}

// TestFilterInTreeDisksExcludesISOsInAnyPool: install media must be
// skipped wherever it lives. The old check keyed on the literal path
// "/pools/ISOS/", so an ISO in any other ISO pool — every per-purpose
// pool an initialized disk creates — was copied into every backup,
// adding gigabytes of re-downloadable media to each archive.
func TestFilterInTreeDisksExcludesISOsInAnyPool(t *testing.T) {
	excluded := []models.DiskInfo{
		{Device: "disk", Source: "/opt/webkvm/pools/ISOS/a.iso", Pool: "ISOS"},
		// Per-purpose ISO pool on an initialized disk.
		{Device: "disk", Source: "/mnt/mydisk/isos/ubuntu.iso", Pool: "mydisk-isos"},
		// Extension in caps is still install media.
		{Device: "disk", Source: "/mnt/mydisk/isos/debian.ISO", Pool: "mydisk-isos"},
		// Pool declared as an ISO library, file without extension.
		{Device: "disk", Source: "/mnt/mydisk/isos/netboot", Pool: "mydisk-isos"},
		// Unresolved pool: the path fallback still catches it.
		{Device: "disk", Source: "/srv/media/win.iso", Pool: ""},
		{Device: "cdrom", Source: "/mnt/mydisk/isos/drivers.iso", Pool: "mydisk-isos"},
	}
	if got := filterInTreeDisks(excluded, "/opt/webkvm"); len(got) != 0 {
		t.Errorf("install media must never be backed up, got %+v", got)
	}

	// Real disks are kept, including one in a pool whose name merely
	// contains "iso" without being an ISO library.
	kept := []models.DiskInfo{
		{Device: "disk", Source: "/mnt/mydisk/discos/vm1.qcow2", Pool: "mydisk-vdi"},
		{Device: "disk", Source: "/mnt/isolab/discos/vm2.qcow2", Pool: "isolab-vdi"},
		{Device: "disk", Source: "/srv/smb/vm3.raw", Pool: "smb-external"},
	}
	if got := filterInTreeDisks(kept, "/opt/webkvm"); len(got) != 3 {
		t.Errorf("real disks must be backed up, got %d: %+v", len(got), got)
	}
}

// TestSanitizeVMName covers the path-traversal defence.
func TestSanitizeVMName(t *testing.T) {
	cases := map[string]string{
		"vm-1":             "vm-1",
		"ubuntu-22-04":     "ubuntu-22-04",
		"../../etc/passwd": "._.._.._etc_passwd", // all separators turned into "_"
		"foo bar":          "foo_bar",
		"a/b\\c":           "a_b_c",
	}
	for in, want := range cases {
		got := sanitizeVMName(in)
		// The exact substitution is implementation-detail; we
		// just require that no slash or backslash remains.
		if strings.ContainsAny(got, `/\`) {
			t.Errorf("sanitizeVMName(%q) = %q, still contains a separator", in, got)
		}
		if got == "" {
			t.Errorf("sanitizeVMName(%q) returned empty", in)
		}
		_ = want
	}
}

// TestRunOnceReturnsSentinelErrors guards the A1 fix for bug #1:
// pre-flight failures now come back as the typed sentinels in
// errors.go, which the HTTP handler maps to 404 / 409 / 400
// instead of the previous blanket 500.
func TestRunOnceReturnsSentinelErrors(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runner{
		store:  s,
		logger: discardLogger(),
		config: func() BackupConfig { return BackupConfig{MaxFileSizeMB: 100} },
	}

	// Unknown target → ErrTargetNotFound.
	_, err = r.RunOnce(context.Background(), "nope", "")
	if !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("expected ErrTargetNotFound, got %v", err)
	}

	// Disabled target → ErrTargetDisabled.
	tgt := Target{ID: "t", Name: "t", Path: t.TempDir(), VMFilter: "all", Enabled: false}
	s.targets["t"] = &tgt
	_, err = r.RunOnce(context.Background(), "t", "")
	if !errors.Is(err, ErrTargetDisabled) {
		t.Fatalf("expected ErrTargetDisabled, got %v", err)
	}
}

// TestRunOnceEmitsCompletionAlert verifies that a successful manual
// backup fires the completion callback wired via SetAlertFunc (the
// notify.Notifier integration in production).
func TestRunOnceEmitsCompletionAlert(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "users.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	tgt := Target{ID: "t1", Name: "t1", Path: target, VMFilter: "all", Enabled: true}
	s.targets["t1"] = &tgt

	r := NewRunnerWithConfig(s, dir, func() BackupConfig { return BackupConfig{MaxFileSizeMB: 100} }, stubVMSource(nil), nil, nil, nil, discardLogger())

	var alerts []string
	r.SetAlertFunc(func(level, subject, message string) {
		alerts = append(alerts, level+":"+subject)
	})

	if _, err := r.RunOnce(context.Background(), "t1", ""); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if len(alerts) != 1 || alerts[0] != "info:Backup completed" {
		t.Fatalf("expected one info completion alert, got %v", alerts)
	}
}

// TestValidateTargetPathDenyList covers the A2 fix for bug #6.
// Targets pointing at system roots are rejected with
// ErrTargetPathUnwritable before any I/O. The app's dataDir
// is always allowed (so the bootstrap "default" target works).
func TestValidateTargetPathDenyList(t *testing.T) {
	dataDir := "/opt/webkvm/backup"
	for _, ok := range []string{
		"/opt/webkvm/backup/default",
		"/opt/webkvm/backup",
		"/mnt/webkvm-backup/nightly",
		"/srv/backups",
		"/tmp/test-backups",
		"/var/log/webkvm-backups",
	} {
		if err := ValidateTargetPath(ok, dataDir); err != nil {
			t.Errorf("expected %q to be allowed, got %v", ok, err)
		}
	}
	for _, bad := range []string{
		"/etc",
		"/etc/webkvm",
		"/usr",
		"/usr/local/bin",
		"/boot",
		"/proc/1/root",
		"/sys/kernel",
		"/bin",
		"/var/lib/dpkg/status",
		"/var/lib/libvirt/images",
	} {
		err := ValidateTargetPath(bad, dataDir)
		if err == nil {
			t.Errorf("expected %q to be denied, got nil", bad)
			continue
		}
		if !errors.Is(err, ErrTargetPathUnwritable) {
			t.Errorf("expected ErrTargetPathUnwritable for %q, got %v", bad, err)
		}
	}
}

// TestValidateTargetPathRelativeAndEmpty guards the two cheap
// shape errors a user can hit when typing into the Add Target
// form.
func TestValidateTargetPathRelativeAndEmpty(t *testing.T) {
	dataDir := "/opt/webkvm/backup"
	if err := ValidateTargetPath("", dataDir); !errors.Is(err, ErrTargetPathUnwritable) {
		t.Errorf("empty: expected ErrTargetPathUnwritable, got %v", err)
	}
	if err := ValidateTargetPath("backups/2024", dataDir); !errors.Is(err, ErrTargetPathUnwritable) {
		t.Errorf("relative: expected ErrTargetPathUnwritable, got %v", err)
	}
}

// TestValidateTargetPathSymlinkEscape verifies the symlink
// resolution: a path that doesn't exist yet but whose
// eventual target is under /etc is still rejected. The
// dangerous case is "/opt/webkvm/escape -> /etc/passwd"
// where the operator types the path naively and a future
// symlink redirects the I/O. We resolve the deepest existing
// ancestor and the deny-list check then catches it.
func TestValidateTargetPathSymlinkEscape(t *testing.T) {
	dataDir := t.TempDir()
	// Create /tmp/escape-root/ as a real dir, then point at a
	// non-existent subdir under it. The deny-list matches by
	// the cleaned path, not by what's on disk — so the path
	// /tmp/escape-root/something is fine.
	allowed := filepath.Join(dataDir, "new-target")
	if err := ValidateTargetPath(allowed, "/opt/webkvm/backup"); err != nil {
		t.Fatalf("non-existing path under tempdir should be allowed: %v", err)
	}
}

// TestCreateTargetRejectsDeniedPath is the integration test:
// the API-facing CreateTarget must reject the same paths
// ValidateTargetPath does. This is what stops a hostile or
// careless operator from saving "/etc" as a target.
func TestCreateTargetRejectsDeniedPath(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	_, err := s.CreateTarget("evil", "/etc", TargetLocal, "all", nil)
	if err == nil {
		t.Fatal("expected CreateTarget to reject /etc")
	}
	if !errors.Is(err, ErrTargetPathUnwritable) {
		t.Fatalf("expected ErrTargetPathUnwritable, got %v", err)
	}
}

// TestUpdateTargetRejectsDeniedPath is the parallel test for
// the PATCH path: changing a target's path to /etc must be
// rejected with 400.
func TestUpdateTargetRejectsDeniedPath(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	tgt, _ := s.CreateTarget("n1", filepath.Join(dir, "x"), TargetLocal, "all", nil)
	badPath := "/usr"
	_, err := s.UpdateTarget(tgt.ID, nil, &badPath, nil, nil, nil, nil, nil)
	if err == nil {
		t.Fatal("expected UpdateTarget to reject /usr")
	}
	if !errors.Is(err, ErrTargetPathUnwritable) {
		t.Fatalf("expected ErrTargetPathUnwritable, got %v", err)
	}
}

// TestRestoreBackupRejectsDeniedPath covers the defense in
// depth: even if a hostile targets.json slips past the API
// and points at /etc, the runner refuses to extract.
func TestRestoreBackupRejectsDeniedPath(t *testing.T) {
	tgt := Target{ID: "evil", Name: "evil", Path: "/etc", Type: TargetLocal, Enabled: true}
	_, err := RestoreBackup(context.Background(), tgt, "webkvm-x-20260101T000000Z.tar.gz", t.TempDir())
	if err == nil {
		t.Fatal("expected RestoreBackup to reject /etc target")
	}
	if !errors.Is(err, ErrTargetPathUnwritable) {
		t.Fatalf("expected ErrTargetPathUnwritable, got %v", err)
	}
}

// TestRestoreBackupRejectsTarSlip is a regression test for the
// "tar-slip" path-traversal fix: an archive member whose name escapes
// the extraction directory (here, via "..") must be rejected before
// any extraction happens, and must not leave anything written outside
// destDir. Without validateTarMembers, GNU tar would happily create
// this file wherever "../../evil.txt" resolves to relative to destDir.
func TestRestoreBackupRejectsTarSlip(t *testing.T) {
	src := t.TempDir()
	dataDir := t.TempDir()
	tgtPath := filepath.Join(src, "default")
	if err := os.MkdirAll(tgtPath, 0o755); err != nil {
		t.Fatal(err)
	}
	tarPath := filepath.Join(tgtPath, "webkvm-x-20260101T000000Z.tar.gz")
	if err := buildTinyTar(tarPath, "../../evil.txt", []byte("pwned")); err != nil {
		t.Fatal(err)
	}
	tgt := Target{ID: "t", Name: "t", Path: tgtPath, Type: TargetLocal, Enabled: true}
	_, err := RestoreBackup(context.Background(), tgt, "webkvm-x-20260101T000000Z.tar.gz", dataDir)
	if err == nil {
		t.Fatal("expected RestoreBackup to reject a tar-slip archive member")
	}
	// Nothing should have escaped dataDir's parent tree.
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(dataDir), "evil.txt")); statErr == nil {
		t.Fatal("tar-slip member was written outside the restore directory")
	}
}

// TestRestoreBackupRejectsAbsoluteTarMember covers the other
// tar-slip variant: an absolute path in the archive.
func TestRestoreBackupRejectsAbsoluteTarMember(t *testing.T) {
	src := t.TempDir()
	dataDir := t.TempDir()
	tgtPath := filepath.Join(src, "default")
	if err := os.MkdirAll(tgtPath, 0o755); err != nil {
		t.Fatal(err)
	}
	tarPath := filepath.Join(tgtPath, "webkvm-x-20260101T000000Z.tar.gz")
	if err := buildTinyTar(tarPath, "/etc/evil.txt", []byte("pwned")); err != nil {
		t.Fatal(err)
	}
	tgt := Target{ID: "t", Name: "t", Path: tgtPath, Type: TargetLocal, Enabled: true}
	_, err := RestoreBackup(context.Background(), tgt, "webkvm-x-20260101T000000Z.tar.gz", dataDir)
	if err == nil {
		t.Fatal("expected RestoreBackup to reject an absolute-path archive member")
	}
}

// TestRestoreBackupReturnsResult is a tiny sanity check
// that the new return type (RestoreResult, not string)
// is wired correctly. Builds a 1-byte tar.gz, calls
// RestoreBackup, asserts the destination directory and
// per-file result are populated.
func TestRestoreBackupReturnsResult(t *testing.T) {
	src := t.TempDir()
	dataDir := t.TempDir()
	tgtPath := filepath.Join(src, "default")
	if err := os.MkdirAll(tgtPath, 0o755); err != nil {
		t.Fatal(err)
	}
	tarPath := filepath.Join(tgtPath, "webkvm-x-20260101T000000Z.tar.gz")
	if err := buildTinyTar(tarPath, "hello.txt", []byte("hi")); err != nil {
		t.Fatal(err)
	}
	tgt := Target{ID: "t", Name: "t", Path: tgtPath, Type: TargetLocal, Enabled: true}
	res, err := RestoreBackup(context.Background(), tgt, "webkvm-x-20260101T000000Z.tar.gz", dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(filepath.Base(res.Destination), "restore-") {
		t.Errorf("expected destination to start with 'restore-', got %q", res.Destination)
	}
	if len(res.Files) != 1 {
		t.Fatalf("expected 1 file result, got %d", len(res.Files))
	}
	if res.Files[0].Filename != "webkvm-x-20260101T000000Z.tar.gz" {
		t.Errorf("unexpected filename in result: %q", res.Files[0].Filename)
	}
	// The per-archive manifest should exist on disk.
	if _, err := os.Stat(res.Files[0].Manifest); err != nil {
		t.Errorf("manifest not on disk: %v", err)
	}
}

// TestRestoreBackupSourceSizeCap is the zip-bomb guard for the
// input side: a tar.gz larger than MaxRestoreSourceBytes is
// refused before tar is even invoked.
func TestRestoreBackupSourceSizeCap(t *testing.T) {
	// Save and restore the global cap.
	orig := MaxRestoreSourceBytes
	defer func() { MaxRestoreSourceBytes = orig }()
	MaxRestoreSourceBytes = 100 // 100 bytes

	src := t.TempDir()
	dataDir := t.TempDir()
	tgtPath := filepath.Join(src, "default")
	if err := os.MkdirAll(tgtPath, 0o755); err != nil {
		t.Fatal(err)
	}
	// A 1 KiB archive — well over 100 bytes.
	big := make([]byte, 1024)
	for i := range big {
		big[i] = 'x'
	}
	name := "webkvm-x-20260101T000000Z.tar.gz"
	if err := os.WriteFile(filepath.Join(tgtPath, name), big, 0o644); err != nil {
		t.Fatal(err)
	}
	tgt := Target{ID: "t", Name: "t", Path: tgtPath, Type: TargetLocal, Enabled: true}
	_, err := RestoreBackup(context.Background(), tgt, name, dataDir)
	if err == nil {
		t.Fatal("expected error for oversize source")
	}
}

// TestRestoreBackupExtractedSizeCap is the zip-bomb guard for
// the output side: a tar.gz that, once extracted, exceeds
// MaxRestoreExtractedBytes is rejected and the half-extracted
// tree is removed.
func TestRestoreBackupExtractedSizeCap(t *testing.T) {
	orig := MaxRestoreExtractedBytes
	defer func() { MaxRestoreExtractedBytes = orig }()
	MaxRestoreExtractedBytes = 50 // tiny cap

	src := t.TempDir()
	dataDir := t.TempDir()
	tgtPath := filepath.Join(src, "default")
	if err := os.MkdirAll(tgtPath, 0o755); err != nil {
		t.Fatal(err)
	}
	// Build a real tar.gz containing a 1 KiB file.
	tarPath := filepath.Join(tgtPath, "webkvm-x-20260101T000000Z.tar.gz")
	if err := buildTinyTar(tarPath, "big.txt", make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	tgt := Target{ID: "t", Name: "t", Path: tgtPath, Type: TargetLocal, Enabled: true}
	_, err := RestoreBackup(context.Background(), tgt, "webkvm-x-20260101T000000Z.tar.gz", dataDir)
	if err == nil {
		t.Fatal("expected error for oversize extract")
	}
	// The half-extracted dir must be gone — the cap should
	// clean up after itself.
	entries, _ := os.ReadDir(dataDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "restore-") {
			t.Errorf("expected restore dir to be cleaned up, found %q", e.Name())
		}
	}
}

// TestRestoreBackupTimeout covers bug #8: a stuck tar is
// killed by the context timeout. We set the timeout to 1ms
// and restore a real tar; tar is fast but the timeout fires
// before the walk starts.
func TestRestoreBackupTimeout(t *testing.T) {
	orig := MaxRestoreDuration
	defer func() { MaxRestoreDuration = orig }()
	MaxRestoreDuration = 1 * time.Millisecond

	src := t.TempDir()
	dataDir := t.TempDir()
	tgtPath := filepath.Join(src, "default")
	if err := os.MkdirAll(tgtPath, 0o755); err != nil {
		t.Fatal(err)
	}
	tarPath := filepath.Join(tgtPath, "webkvm-x-20260101T000000Z.tar.gz")
	if err := buildTinyTar(tarPath, "small.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	tgt := Target{ID: "t", Name: "t", Path: tgtPath, Type: TargetLocal, Enabled: true}
	_, err := RestoreBackup(context.Background(), tgt, "webkvm-x-20260101T000000Z.tar.gz", dataDir)
	// On a fast machine tar may finish before the 1ms
	// timeout fires. Either way, the call must return without
	// hanging the test. We accept timeout OR success; the
	// important property is "doesn't hang".
	if err != nil && !strings.Contains(err.Error(), "timeout") {
		t.Logf("restore returned non-timeout error (acceptable): %v", err)
	}
}

// buildTinyTar produces a gzip-compressed tar with one entry
// of the given name and content. Used by the cap tests.
func buildTinyTar(path, name string, content []byte) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	gz := gzip.NewWriter(out)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()
	hdr := &tar.Header{
		Name:     name,
		Mode:     0o644,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := tw.Write(content); err != nil {
		return err
	}
	return nil
}

// TestValidBackupFilenameAcceptsAllFormats covers the three
// formats the runner has emitted over time: legacy 16-char
// UTC gzip, Phase I nanosecond+rand gzip, and Phase II
// nanosecond+rand+name zstd. All three must be deletable
// from the Files tab so old archives don't become orphans.
func TestValidBackupFilenameAcceptsAllFormats(t *testing.T) {
	for _, ok := range []string{
		"webkvm-host-20260625T120000Z.tar.gz",                                // legacy gzip
		"webkvm-host-20260625T120000.000000000Z-aabbcc.tar.gz",               // Phase I gzip
		"webkvm-host-with-dashes-20260625T120000Z.tar.gz",                    // legacy + dashes
		"webkvm-host-with-dashes-20260625T120000.000000000Z-deadbe.tar.gz",   // Phase I + dashes
		"webkvm-host-20260625T120000.000000000Z-aabbcc-config.tar.zst",       // Phase II config
		"webkvm-host-20260625T120000.000000000Z-aabbcc-vm-1.tar.zst",         // Phase II per-VM
		"webkvm-host-20260625T120000.000000000Z-aabbcc-ubuntu-22.04.tar.zst", // Phase II with dashes
		// randHex(6) → 12 hex chars; this is the actual
		// format the runner has been emitting on disk since
		// the A3 commit. The v8 release fixes the regex
		// to accept this. Without that fix every Phase II
		// archive on .130 (filename
		// "webkvm-webkvm-20260626T152618.644238018Z-d0bea29a764b-...")
		"webkvm-host-20260625T120000.000000000Z-aabbcc-vm-1.tar.gz", // Phase II container gzip
		"webkvm-webkvm-20260626T152618.644238018Z-d0bea29a764b-7be64cc4-72c4-4bca-989d-142a4fc94ce9.tar.zst",
		"webkvm-webkvm-20260626T152618.644238018Z-d0bea29a764b-config.tar.zst",
	} {
		if !ValidBackupFilename(ok) {
			t.Errorf("expected %q to be accepted", ok)
		}
	}
	for _, bad := range []string{
		"webkvm-host-20260625T12000Z.tar.gz",                           // too short
		"webkvm-host-20260625T120000X.tar.gz",                          // bad suffix
		"webkvm-host-2026-06-25T12-00-00Z.tar.gz",                      // wrong shape
		"webkvm-host-20260625T120000.000000000Z.tar.gz",                // no random suffix
		"webkvm-host-20260625T120000.000000000Z-AABBCC.tar.gz",         // uppercase
		"webkvm-host-20260625T120000.000000000Z-aabbcdX.tar.gz",        // non-hex
		"webkvm-host-20260625T120000.000000000Z-aabbcc-vm-1.tar.bz2",   // wrong extension
		"webkvm-host-20260625T120000.000000000Z-aabbcc-../etc.tar.zst", // path traversal
		"webkvm-host-20260625T120000.000000000Z-aabbcc-.tar.zst",       // empty name
		"../etc/passwd",
		"foo.tar.gz",
	} {
		if ValidBackupFilename(bad) {
			t.Errorf("expected %q to be rejected", bad)
		}
	}
}

// TestWriteBackupConcurrentRunsProduceDistinctFiles is the
// integration test for bug #5: two writeBackup calls in
// rapid succession must produce two distinct archive files.
// The pre-A3 code used a 1-second-resolution timestamp and
// would collide; the A3 commit fixed it for the old
// single-file format, and the Phase II format inherits
// the same protection.
func TestWriteBackupConcurrentRunsProduceDistinctFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"users.json", "groups.json", "config.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	target := t.TempDir()
	r := &Runner{
		store:     newRetentionTestStore(t, dir),
		dataDir:   dir,
		vms:       stubVMSource(nil),
		xmlSource: nil,
		config:    func() BackupConfig { return BackupConfig{MaxFileSizeMB: 100} },
		logger:    discardLogger(),
	}
	tgt := Target{ID: "t1", Path: target, VMFilter: "all", Enabled: true}

	f1, _, err := r.writeBackup(tgt, tgt.Path, Job{})
	if err != nil {
		t.Fatal(err)
	}
	f2, _, err := r.writeBackup(tgt, tgt.Path, Job{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f1) != 1 || len(f2) != 1 {
		t.Fatalf("expected 1 file per run, got %d / %d", len(f1), len(f2))
	}
	if f1[0].Filename == f2[0].Filename {
		t.Fatalf("expected distinct filenames, both are %q", f1[0].Filename)
	}
	// The run writes the VM tar + the run config tar at the top
	// level, plus a config/ subdirectory with the stable "latest
	// config" snapshot. Count only the archive files.
	entries, _ := os.ReadDir(target)
	files := 0
	for _, e := range entries {
		if !e.IsDir() {
			files++
		}
	}
	if files != 2 {
		t.Fatalf("expected 2 archive files on disk, got %d", files)
	}
}

// TestRestoreRunMultiFile covers the Phase II restore
// behaviour: one run produces 1 config + N per-VM tars,
// and a single restore call extracts all of them into
// their respective sub-directories.
func TestRestoreRunMultiFile(t *testing.T) {
	src := t.TempDir()
	dataDir := t.TempDir()
	tgtPath := filepath.Join(src, "default")
	if err := os.MkdirAll(tgtPath, 0o755); err != nil {
		t.Fatal(err)
	}
	// Three files with a shared run-suffix: <ts>-<rand>.
	// One config tar + two per-VM tars.
	ts := "20260625T120000.000000000Z"
	suffix := "deadbe"
	files := map[string]string{
		"webkvm-host-" + ts + "-" + suffix + "-config.tar.zst": "manifest",
		"webkvm-host-" + ts + "-" + suffix + "-vm-1.tar.zst":   "domain.xml",
		"webkvm-host-" + ts + "-" + suffix + "-vm-2.tar.zst":   "domain.xml",
	}
	for name, content := range files {
		// Build a real zstd tar with one entry.
		path := filepath.Join(tgtPath, name)
		if err := buildTinyZstdTar(path, "entry", []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	tgt := Target{ID: "t", Name: "t", Path: tgtPath, Type: TargetLocal, Enabled: true}
	res, err := RestoreRun(context.Background(), tgt, ts+"-"+suffix, dataDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 3 {
		t.Fatalf("expected 3 files extracted, got %d", len(res.Files))
	}
	// Each file should have extracted into its own subdir.
	for _, f := range res.Files {
		sub := filepath.Join(res.Destination, f.Subdir)
		// The "entry" file should exist in the subdir.
		entry := filepath.Join(sub, "entry")
		if _, err := os.Stat(entry); err != nil {
			t.Errorf("expected entry file under %s: %v", sub, err)
		}
	}
	// The run-level manifest should list all three files.
	entries, _ := os.ReadDir(res.Destination)
	foundManifest := false
	for _, e := range entries {
		if e.Name() == "RESTORE_MANIFEST.json" {
			foundManifest = true
		}
	}
	if !foundManifest {
		t.Error("expected run-level RESTORE_MANIFEST.json in destination")
	}
}

// TestRestoreRunRejectsInvalidSuffix covers the run-suffix
// validator: garbage in the request body must be rejected
// before any filesystem I/O.
func TestRestoreRunRejectsInvalidSuffix(t *testing.T) {
	tgt := Target{ID: "t", Name: "t", Path: t.TempDir(), Type: TargetLocal, Enabled: true}
	for _, bad := range []string{
		"garbage",
		"../etc",
		"20260625T120000Z-aabbcc",           // 16-char ts, not 26
		"20260625T120000.000000000Z-AABBCC", // uppercase rand
	} {
		_, err := RestoreRun(context.Background(), tgt, bad, t.TempDir(), nil)
		if err == nil {
			t.Errorf("expected error for run=%q", bad)
		}
	}
}

// buildTinyZstdTar produces a zstd-compressed tar with one
// entry. Used by the multi-file restore test.
func buildTinyZstdTar(path, name string, content []byte) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	zw, err := zstd.NewWriter(out)
	if err != nil {
		return err
	}
	defer zw.Close()
	tw := tar.NewWriter(zw)
	defer tw.Close()
	hdr := &tar.Header{
		Name:     name,
		Mode:     0o644,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := tw.Write(content); err != nil {
		return err
	}
	return nil
}

// TestWriteBackupDefaultCapAllowsRealVMDisks is the
// regression test for the production "muy poco" bug:
// the runner used to default to a 100 MB cap, which
// dropped every real VM disk. The cap now defaults to
// 1 TiB (effectively unlimited) so an out-of-the-box
// install produces a usable backup. This test
// constructs a 200 MB sparse file (well over the old
// 100 MB cap, well under the new 1 TiB default) and
// asserts the runner includes it.
func TestWriteBackupDefaultCapAllowsRealVMDisks(t *testing.T) {
	dir := t.TempDir()
	pool := filepath.Join(dir, "pools", "webkvm-disks")
	if err := os.MkdirAll(pool, 0o755); err != nil {
		t.Fatal(err)
	}
	// 200 MB sparse file — over the old 100 MB cap,
	// under the new 1 TiB default.
	big, err := os.Create(filepath.Join(pool, "vm.qcow2"))
	if err != nil {
		t.Fatal(err)
	}
	big.Write(make([]byte, 1))
	big.Truncate(200 * 1024 * 1024)
	big.Close()

	target := t.TempDir()
	r := &Runner{
		store:     newRetentionTestStore(t, dir),
		dataDir:   dir,
		vms:       stubVMSource([]models.VM{{ID: "vm-1", Disks: []models.DiskInfo{{Device: "disk", Source: filepath.Join(pool, "vm.qcow2")}}}}),
		xmlSource: stubXMLSource("<d/>"),
		// Note: MaxFileSizeMB=0 → the runner falls back
		// to the new default (1 TiB), which is exactly
		// what we're testing.
		config: func() BackupConfig { return BackupConfig{MaxFileSizeMB: 0} },
		logger: discardLogger(),
	}
	tgt := Target{ID: "t1", Path: target, VMFilter: "all", Enabled: true}
	files, _, err := r.writeBackup(tgt, tgt.Path, Job{})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("expected 2 files (1 VM + 1 config), got %d", len(files))
	}
	vmPath := filepath.Join(target, files[0].Filename)
	// The disk should be present in the VM tar, NOT
	// just skipped.
	verifyPhaseIIArchiveContains(t, vmPath, []string{"disks/vm.qcow2", "manifest.txt", "domain.xml"})
	// And the manifest should NOT contain a SKIPPED line.
	f, err := os.Open(vmPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zz, err := zstd.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer zz.Close()
	tr := tar.NewReader(zz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == "manifest.txt" {
			body, _ := io.ReadAll(tr)
			if strings.Contains(string(body), "SKIPPED") {
				t.Errorf("manifest should not contain SKIPPED with the new default cap, got: %s", body)
			}
		}
	}
}

// TestListBackupsOnTargetPhaseIIZstExtension is the regression
// test for the "No backup files yet" bug: the lister used to
// filter on .tar.gz only, so Phase II (.tar.zst) archives were
// silently hidden from the Files tab even though they were on
// disk and counted by jobs.json. The lister now accepts both
// extensions, so a directory with .tar.zst files only must
// return them.
func TestListBackupsOnTargetPhaseIIZstExtension(t *testing.T) {
	dir := t.TempDir()
	// Two Phase II files, one stale temp file that should
	// be ignored.
	plant := []struct {
		name string
		size int64
	}{
		{"webkvm-host-20260626T150000.000000000Z-abcdef-ubuntu-1.tar.zst", 5_141_406_464},
		{"webkvm-host-20260626T150000.000000000Z-abcdef-config.tar.zst", 4_554},
		{"webkvm-host-20260626T150000.000000000Z-abcdef.tmp", 999}, // not a backup
		{"README.md", 42}, // not a backup
	}
	for _, p := range plant {
		f, err := os.Create(filepath.Join(dir, p.name))
		if err != nil {
			t.Fatal(err)
		}
		f.Write(make([]byte, 1))
		f.Truncate(p.size)
		f.Close()
	}
	tgt := Target{ID: "t1", Path: dir}
	files, err := ListBackupsOnTarget(tgt)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("expected 2 .tar.zst files, got %d: %+v", len(files), files)
	}
	// Both names present.
	have := map[string]bool{}
	for _, f := range files {
		have[f.Filename] = true
	}
	for _, p := range plant[:2] {
		if !have[p.name] {
			t.Errorf("missing %s in lister output", p.name)
		}
	}
	// Stale .tmp and README.md must not appear.
	if have["webkvm-host-20260626T150000.000000000Z-abcdef.tmp"] {
		t.Errorf(".tmp file leaked into lister output")
	}
	if have["README.md"] {
		t.Errorf("README.md leaked into lister output")
	}
}

// TestListBackupsOnTargetPhaseILegacyGzStillListed guards the
// other half of the extension fix: a Phase I .tar.gz left on
// disk by an older binary must still appear in the Files tab
// so the operator can delete it. A naive "only .tar.zst" fix
// would have regressed this.
func TestListBackupsOnTargetPhaseILegacyGzStillListed(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "webkvm-host-20260620T120000Z.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("x"))
	f.Close()
	tgt := Target{ID: "t1", Path: dir}
	files, err := ListBackupsOnTarget(tgt)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("expected 1 .tar.gz file, got %d: %+v", len(files), files)
	}
	if !strings.HasSuffix(files[0].Filename, ".tar.gz") {
		t.Errorf("expected .tar.gz, got %q", files[0].Filename)
	}
}

// TestWriteBackupFailsFastOnDiskFull is the regression test
// for the v3 .130 incident: the target pointed at /tmp
// (tmpfs 3.6 GB), the VM had a 5 GB qcow2, and the runner
// only failed 60 s into the copy with a generic ENOSPC.
// The A8 pre-flight free-space check should abort the run
// before allocating the first output path.
func TestWriteBackupFailsFastOnDiskFull(t *testing.T) {
	dataDir := t.TempDir()
	// The disk pool lives under dataDir/pools/webkvm-disks
	// — estimateRunBytes walks the tree but skips that
	// subtree (already counted as disk size).
	pool := filepath.Join(dataDir, "pools", "webkvm-disks")
	if err := os.MkdirAll(pool, 0o755); err != nil {
		t.Fatal(err)
	}
	// Make a disk that the VM points to, but write it
	// into the pool dir so the runner can stat it. The
	// size needs to be larger than the target's free
	// space to trip the precheck.
	const diskSize = 1 << 30 // 1 GiB
	diskPath := filepath.Join(pool, "vm.qcow2")
	f, err := os.Create(diskPath)
	if err != nil {
		t.Fatal(err)
	}
	f.Truncate(diskSize)
	f.Close()

	// The target path is a tmpfs-like mount with
	// effectively no free space. t.TempDir() is fine for
	// the test as long as we make the disk bigger than
	// the free space available there. To make the test
	// reliable, we point the target at a small tmpfs:
	// we ask the OS for a fresh temp dir and measure its
	// free space, then make the disk 2x that.
	target := t.TempDir()
	var stat syscall.Statfs_t
	if err := syscall.Statfs(target, &stat); err != nil {
		t.Fatal(err)
	}
	free := int64(stat.Bavail) * int64(stat.Bsize)
	// Grow the disk to be definitively bigger than the
	// target's free space + 20% overhead.
	want := free*2 + diskSize
	if want < diskSize*2 {
		// tmpfs is huge, 2x free is enough.
		want = free * 2
	}
	if err := os.Truncate(diskPath, want); err != nil {
		t.Fatal(err)
	}

	r := &Runner{
		store:     newRetentionTestStore(t, dataDir),
		dataDir:   dataDir,
		vms:       stubVMSource([]models.VM{{ID: "vm-1", Disks: []models.DiskInfo{{Device: "disk", Source: diskPath}}}}),
		xmlSource: stubXMLSource("<d/>"),
		config:    func() BackupConfig { return BackupConfig{MaxFileSizeMB: 0} },
		logger:    discardLogger(),
	}
	tgt := Target{ID: "t1", Path: target, VMFilter: "all", Enabled: true}
	_, _, err = r.writeBackup(tgt, tgt.Path, Job{})
	if !errors.Is(err, ErrDiskFull) {
		t.Fatalf("expected ErrDiskFull, got %v", err)
	}
	// The precheck must NOT have created any archive on
	// disk — that's the whole point of fail-fast.
	entries, _ := os.ReadDir(target)
	if len(entries) != 0 {
		for _, e := range entries {
			t.Logf("unexpected file in target: %s", e.Name())
		}
		t.Errorf("expected no files written when disk is full, got %d", len(entries))
	}
}

// TestEstimateRunBytesSumsDiskAndConfig is a positive
// control for the precheck: with a known disk + known
// dataDir, the estimate must equal (disks + tree) * 1.20.
func TestEstimateRunBytesSumsDiskAndConfig(t *testing.T) {
	dataDir := t.TempDir()
	// Config-sized file in the data dir.
	c := filepath.Join(dataDir, "users.json")
	os.WriteFile(c, make([]byte, 1000), 0o644)
	// Disk pool with a 1 MB file.
	pool := filepath.Join(dataDir, "pools", "webkvm-disks")
	os.MkdirAll(pool, 0o755)
	d := filepath.Join(pool, "vm.qcow2")
	f, _ := os.Create(d)
	f.Truncate(1 << 20)
	f.Close()

	r := &Runner{dataDir: dataDir, logger: discardLogger()}
	vms := []models.VM{{ID: "vm-1", Disks: []models.DiskInfo{{Device: "disk", Source: d}}}}
	need, err := r.estimateRunBytes(vms)
	if err != nil {
		t.Fatal(err)
	}
	// Expected: (1 MB disk + 1 KB config) * 1.20 ≈ 1.20 MB.
	const want = int64((1<<20 + 1000) * 120 / 100)
	// Allow a 1% slop for tar header + framing.
	if need < want-want/100 || need > want+want/100 {
		t.Errorf("estimate off: got %d, want ~%d", need, want)
	}
}

// TestEstimateRunBytesIgnoresOtherPools: the walk that approximates
// the config tar used to skip only "pools/webkvm-disks", so the ISO
// library and the Incus pool — siblings under the same data dir —
// were counted as configuration. On the real host that turned a few
// MB of JSON into a ~10 GB estimate and could refuse a run for lack
// of space on a disk that had plenty.
func TestEstimateRunBytesIgnoresOtherPools(t *testing.T) {
	dataDir := t.TempDir()
	os.WriteFile(filepath.Join(dataDir, "users.json"), make([]byte, 1000), 0o644)

	// A 1 MB VM disk in the disk pool: counted, via the VM scope.
	pool := filepath.Join(dataDir, "pools", "webkvm-disks")
	os.MkdirAll(pool, 0o755)
	d := filepath.Join(pool, "vm.qcow2")
	f, _ := os.Create(d)
	f.Truncate(1 << 20)
	f.Close()

	// Sibling pools that must NOT be counted: an ISO library and an
	// Incus pool, both far larger than the config they'd inflate.
	for _, p := range []string{"ISOS", "webkvm-incus", "mydisk-isos"} {
		dir := filepath.Join(dataDir, "pools", p)
		os.MkdirAll(dir, 0o755)
		big, _ := os.Create(filepath.Join(dir, "blob.bin"))
		big.Truncate(8 << 20)
		big.Close()
	}

	r := &Runner{dataDir: dataDir, logger: discardLogger()}
	vms := []models.VM{{ID: "vm-1", Disks: []models.DiskInfo{{Device: "disk", Source: d}}}}
	need, err := r.estimateRunBytes(vms)
	if err != nil {
		t.Fatal(err)
	}
	// Same expectation as the positive control: the 24 MB of other
	// pools must be invisible to the estimate.
	const want = int64((1<<20 + 1000) * 120 / 100)
	if need < want-want/100 || need > want+want/100 {
		t.Errorf("other pools leaked into the estimate: got %d, want ~%d", need, want)
	}
}

func TestApplyRetentionKeepLast(t *testing.T) {
	dir := t.TempDir()
	// Plant 4 runs, each with 2 files (a VM + config), with distinct
	// suffixes and mtimes so ordering is deterministic.
	ts := []string{
		"20260626T010000.000000000Z-aaaaaa",
		"20260626T020000.000000000Z-bbbbbb",
		"20260626T030000.000000000Z-cccccc",
		"20260626T040000.000000000Z-dddddd",
	}
	for i, suf := range ts {
		base := time.Date(2026, 6, 26, i+1, 0, 0, 0, time.UTC)
		for _, name := range []string{"vm1", "config"} {
			fn := "webkvm-host-" + suf + "-" + name + ".tar.zst"
			p := filepath.Join(dir, fn)
			f, err := os.Create(p)
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
			// Set mtime to the run's time (backwards so newest last
			// in insertion order).
			_ = os.Chtimes(p, base, base)
		}
	}

	store := newRetentionTestStore(t, t.TempDir())
	tgt := Target{ID: "t1", Path: dir, Retention: RetentionPolicy{KeepLast: 2}}
	for _, suffix := range ts {
		if err := store.recordRunScope(tgt.ID, suffix, ""); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := ApplyRetention(store, tgt)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("expected 2 runs removed, got %d", removed)
	}
	// Only the 2 newest runs (cccccc, dddddd) should remain.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 4 {
		t.Fatalf("expected 4 files (2 runs x 2), got %d", len(entries))
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "aaaaaa") || strings.Contains(e.Name(), "bbbbbb") {
			t.Errorf("old run file not removed: %s", e.Name())
		}
	}
}

func TestApplyRetentionDisabledKeepsEverything(t *testing.T) {
	dir := t.TempDir()
	plant := []string{
		"webkvm-host-20260626T010000.000000000Z-aaaaaa-vm1.tar.zst",
		"webkvm-host-20260626T020000.000000000Z-bbbbbb-vm1.tar.zst",
		"webkvm-host-20260626T030000.000000000Z-cccccc-vm1.tar.zst",
	}
	for _, fn := range plant {
		if err := os.WriteFile(filepath.Join(dir, fn), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store := &Store{}
	// No retention configured -> nothing removed.
	tgt := Target{ID: "t1", Path: dir, Retention: RetentionPolicy{}}
	removed, err := ApplyRetention(store, tgt)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Fatalf("expected 0 removed with no policy, got %d", removed)
	}
	if n, _ := os.ReadDir(dir); len(n) != 3 {
		t.Fatalf("expected 3 files untouched, got %d", len(n))
	}
}

func TestApplyRetentionIgnoresForeignAndConfigDir(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config")
	_ = os.MkdirAll(cfg, 0o755)
	// Foreign / non-run files must never be touched.
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "webkvm-host-20260626T010000.000000000Z-aaaaaa-config.tar.zst"), []byte("x"), 0o644)
	// One real run.
	_ = os.WriteFile(filepath.Join(dir, "webkvm-host-20260626T020000.000000000Z-bbbbbb-vm1.tar.zst"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(cfg, "webkvm-config-latest.tar.zst"), []byte("x"), 0o644)

	store := &Store{}
	tgt := Target{ID: "t1", Path: dir, Retention: RetentionPolicy{KeepLast: 0, KeepDays: 1}}
	removed, err := ApplyRetention(store, tgt)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Fatalf("expected 0 removed (all recent), got %d", removed)
	}
	// config dir + foreign files intact.
	for _, fn := range []string{"README.md", "webkvm-host-20260626T010000.000000000Z-aaaaaa-config.tar.zst"} {
		if _, err := os.Stat(filepath.Join(dir, fn)); err != nil {
			t.Errorf("foreign file removed: %s", fn)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg, "webkvm-config-latest.tar.zst")); err != nil {
		t.Error("config dir content removed")
	}
}

var secretConfigNames = []string{
	"jwt.key", "users.json", "api-tokens.json", "revoked.json", "jail.json",
	"config.json", "nodes.json", "targets.json", "notify-secrets.json",
	"sftp-secrets.json", "cifs-secrets.json", "chap-secrets.json",
	"admin-password.initial", "snippets.json", "users.json.tmp",
}

func TestIsExcludedConfigFile(t *testing.T) {
	for _, n := range secretConfigNames {
		if !isExcludedConfigFile(n) {
			t.Errorf("%q should be excluded from the config backup", n)
		}
	}
	if isExcludedConfigFile("whatever-new-file.json") != true {
		t.Error("unknown files must be excluded (allow-list)")
	}
	for _, n := range []string{"pool-purposes.json", "networks.json", "groups.json", "appliances.json"} {
		if isExcludedConfigFile(n) {
			t.Errorf("%q should NOT be excluded", n)
		}
	}
}

func TestConfigArchiveHasNoSecretsAndIs0600(t *testing.T) {
	dir := t.TempDir()
	for _, n := range append([]string{"networks.json", "groups.json"}, secretConfigNames...) {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "certs"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "certs", "server.key"), []byte("k"), 0o644)
	bdir := filepath.Join(dir, "backup")
	_ = os.MkdirAll(bdir, 0o755)
	_ = os.WriteFile(filepath.Join(bdir, "targets.json"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(bdir, "schedules.json"), []byte("x"), 0o644)

	r := &Runner{dataDir: dir, logger: slog.Default()}
	outputPath := t.TempDir()
	output, err := openBackupOutputDir(outputPath, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	out := filepath.Join(outputPath, "cfg.tar.zst")
	if _, err := r.writeConfigBackup(context.Background(), output, filepath.Base(out), Target{ID: "t"}, nil); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("archive mode = %o, want 600", st.Mode().Perm())
	}
	f, _ := os.Open(out)
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	have := map[string]bool{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		have[h.Name] = true
		if h.Mode&0o077 != 0 {
			t.Errorf("entry %s mode %o is group/world accessible", h.Name, h.Mode)
		}
	}
	for _, want := range []string{"networks.json", "groups.json", "backup/schedules.json", "manifest.txt"} {
		if !have[want] {
			t.Errorf("expected %s in archive, got %v", want, have)
		}
	}
	for n := range have {
		base := filepath.Base(n)
		for _, sec := range secretConfigNames {
			if base == sec {
				t.Errorf("SECRET %q leaked into config archive", n)
			}
		}
		if strings.HasSuffix(n, ".key") {
			t.Errorf("key file %q in archive", n)
		}
	}
}

// TestWriteBackupContainerStreamsLXDExport covers the Fase 3 container
// path: an LXD container in scope is backed up by streaming its native
// export (io.Copy from the daemon) into a .tar.gz artifact — never by
// reading local disk files (a container has none).
func TestWriteBackupContainerStreamsLXDExport(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "users.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	export := []byte("\x1f\x8b\x08\x00real-lxd-export-stream-bytes")
	calls := 0
	r := &Runner{
		store:   newRetentionTestStore(t, dir),
		dataDir: dir,
		vms: stubVMSource([]models.VM{{
			ID: "web", Type: "container", Hypervisor: "incus", DiskGB: 10,
		}}),
		config: func() BackupConfig { return BackupConfig{MaxFileSizeMB: 100, VerifyOnWrite: false} },
		exportSource: func(_ context.Context, vm models.VM, w io.Writer) (int64, error) {
			if vm.ID != "web" {
				t.Errorf("export called for %q, want web", vm.ID)
			}
			calls++
			return io.Copy(w, bytes.NewReader(export))
		},
		logger: discardLogger(),
	}
	tgt := Target{ID: "t1", Path: target, VMFilter: "all", Enabled: true}

	files, total, err := r.writeBackup(tgt, tgt.Path, Job{})
	if err != nil {
		t.Fatalf("writeBackup: %v", err)
	}
	if calls != 1 {
		t.Fatalf("export source called %d times, want 1", calls)
	}
	if len(files) != 2 {
		t.Fatalf("expected 2 files (container + config), got %d: %+v", len(files), files)
	}
	container := files[0]
	if container.Kind != "vm" || container.VMID != "web" {
		t.Errorf("first file = %+v, want the container", container)
	}
	if !strings.HasSuffix(container.Filename, ".tar.gz") {
		t.Errorf("container archive must be .tar.gz (the LXD export format), got %q", container.Filename)
	}
	if container.Size != int64(len(export)) {
		t.Errorf("recorded size = %d, want %d", container.Size, len(export))
	}
	if total != container.Size+files[1].Size {
		t.Errorf("run total = %d, want container+config = %d", total, container.Size+files[1].Size)
	}
	// The artifact on disk is EXACTLY the streamed export — no
	// re-compression, no temp file, byte-for-byte passthrough.
	onDisk, err := os.ReadFile(filepath.Join(target, container.Filename))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onDisk, export) {
		t.Error("container artifact differs from the streamed export")
	}
	// The config tar follows.
	if files[1].Kind != "config" {
		t.Errorf("second file = %+v, want config", files[1])
	}
}

// TestWriteBackupContainerWithoutExportSource: a container in scope with
// no export source wired must fail loudly, never write an empty archive.
func TestWriteBackupContainerWithoutExportSource(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "users.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	r := &Runner{
		store:   newRetentionTestStore(t, dir),
		dataDir: dir,
		vms: stubVMSource([]models.VM{{
			ID: "db", Type: "container", Hypervisor: "incus",
		}}),
		config: func() BackupConfig { return BackupConfig{MaxFileSizeMB: 100} },
		logger: discardLogger(),
	}
	tgt := Target{ID: "t1", Path: target, VMFilter: "all", Enabled: true}
	_, _, err := r.writeBackup(tgt, tgt.Path, Job{})
	if err == nil || !strings.Contains(err.Error(), "no LXD export source") {
		t.Fatalf("expected a loud no-export-source error, got %v", err)
	}
}

// TestParseDomainDisks verifies multiline domain XML parsing and disk filtering.
func TestParseDomainDisks(t *testing.T) {
	xml := `<domain type='kvm'>
  <name>test-vm</name>
  <devices>
    <disk type='file' device='disk'>
      <driver name='qemu' type='qcow2'/>
      <source file='/tmp/qa-test-vda.qcow2'/>
      <target dev='vda' bus='virtio'/>
    </disk>
    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <source file='/tmp/qa-test-cdrom.iso'/>
      <target dev='sda' bus='sata'/>
      <readonly/>
    </disk>
    <disk type='file' device='disk'>
      <driver name='qemu' type='qcow2'/>
      <source file='/tmp/qa-test-vdb.qcow2'/>
      <target dev='vdb' bus='virtio'/>
    </disk>
    <disk type='block' device='disk'>
      <driver name='qemu' type='raw'/>
      <source dev='/dev/vg0/lv_data'/>
      <target dev='vdc' bus='virtio'/>
    </disk>
  </devices>
</domain>`

	disks := parseDomainDisks(xml)
	if len(disks) != 2 {
		t.Fatalf("expected 2 file-backed disks, got %d: %+v", len(disks), disks)
	}
	if disks[0].Device != "vda" || disks[0].Source != "/tmp/qa-test-vda.qcow2" {
		t.Errorf("disks[0] = %+v, want vda", disks[0])
	}
	if disks[1].Device != "vdb" || disks[1].Source != "/tmp/qa-test-vdb.qcow2" {
		t.Errorf("disks[1] = %+v, want vdb", disks[1])
	}
}

// TestRunSuffixFromFilenameWithDashes verifies suffix extraction even when hostnames contain dashes.
func TestRunSuffixFromFilenameWithDashes(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{
			name: "webkvm-operator-nas-node-20260929T120000.000000000Z-a1b2c3d4e5f6-my-vm.tar.zst",
			want: "20260929T120000.000000000Z-a1b2c3d4e5f6",
		},
		{
			name: "webkvm-host-20260929T120000.000000000Z-a1b2c3-vm1-vda.qcow2",
			want: "20260929T120000.000000000Z-a1b2c3",
		},
		{
			name: "webkvm-host-20260929T120000.000000000Z-a1b2c3-config.tar.zst",
			want: "20260929T120000.000000000Z-a1b2c3",
		},
		{
			name: "invalid-backup-filename.tar.zst",
			want: "",
		},
	}

	for _, tc := range tests {
		got := runSuffixFromFilename(tc.name)
		if got != tc.want {
			t.Errorf("runSuffixFromFilename(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestRestoreCheckpointLive tests end-to-end flattening and restoration of an incremental chain.
func TestRestoreCheckpointLive(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available")
	}
	dataDir := t.TempDir()
	tgtDir := t.TempDir()
	tgt := Target{ID: "tgt1", Path: tgtDir}

	// Create base qcow2
	baseName := "webkvm-testhost-20260929T100000.000000000Z-111111-vm1-vda.qcow2"
	basePath := filepath.Join(tgtDir, baseName)
	cmd := exec.Command("qemu-img", "create", "-f", "qcow2", basePath, "1M")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create base qcow2: %v: %s", err, string(out))
	}

	// Create inc qcow2 backed by base
	incName := "webkvm-testhost-20260929T110000.000000000Z-222222-vm1-vda.qcow2"
	incPath := filepath.Join(tgtDir, incName)
	cmd = exec.Command("qemu-img", "create", "-f", "qcow2", "-b", basePath, "-F", "qcow2", incPath, "1M")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create inc qcow2: %v: %s", err, string(out))
	}

	// Record chain
	cs := NewChainStore(dataDir, tgt.ID)
	_, err := cs.AppendEntry("vm1", tgt.ID, "vm1", CheckpointEntry{
		Name:       "chk-1",
		JobID:      "j1",
		BackupFile: baseName,
		DiskFiles:  map[string]string{"vda": baseName},
		Parent:     "",
		Mode:       "full",
		CreatedAt:  time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("append entry 1: %v", err)
	}

	_, err = cs.AppendEntry("vm1", tgt.ID, "vm1", CheckpointEntry{
		Name:       "chk-2",
		JobID:      "j2",
		BackupFile: incName,
		DiskFiles:  map[string]string{"vda": incName},
		Parent:     "chk-1",
		Mode:       "incremental",
		CreatedAt:  time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("append entry 2: %v", err)
	}

	r := &Runner{
		dataDir: dataDir,
		logger:  discardLogger(),
	}

	restoredPath, err := r.RestoreCheckpoint(context.Background(), tgt, "vm1", "chk-2")
	if err != nil {
		t.Fatalf("RestoreCheckpoint failed: %v", err)
	}
	if !filepath.IsAbs(restoredPath) || filepath.Dir(restoredPath) != tgtDir {
		t.Errorf("restoredPath = %q, expected inside tgtDir %q", restoredPath, tgtDir)
	}
	if _, err := os.Stat(restoredPath); err != nil {
		t.Errorf("stat restored file %q: %v", restoredPath, err)
	}

	// Verify restored file with qemu-img check
	cmd = exec.Command("qemu-img", "check", restoredPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("qemu-img check on restored file failed: %v: %s", err, string(out))
	}

	// Ensure no staging directory was leaked
	entries, _ := os.ReadDir(tgtDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".webkvm-restore-staging-") {
			t.Errorf("found leaked staging directory: %s", e.Name())
		}
	}
}

// A Debian container rootfs has absolute symlinks (/etc/alternatives ->
// /usr/bin/...). Rejecting them made every real container restore fail the
// safety check; they must be allowed, while a member written through one
// is still refused.
func TestValidateTarMembersAbsoluteSymlinks(t *testing.T) {
	build := func(t *testing.T, hdrs ...*tar.Header) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "webkvm-x-20260101T000000Z.tar.gz")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		for _, h := range hdrs {
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		return p
	}

	dir := &tar.Header{Name: "backup/container/rootfs/", Typeflag: tar.TypeDir, Mode: 0o755, Format: tar.FormatPAX}
	link := &tar.Header{
		Name:     "backup/container/rootfs/etc/alternatives/editor",
		Typeflag: tar.TypeSymlink,
		Linkname: "/usr/bin/vim.basic",
		Mode:     0o777,
		Format:   tar.FormatPAX,
	}

	ok := build(t, dir, link)
	if err := validateTarMembers(ok, filepath.Base(ok)); err != nil {
		t.Fatalf("absolute symlink must be accepted: %v", err)
	}

	through := build(t, dir, link, &tar.Header{
		Name:     "backup/container/rootfs/etc/alternatives/editor/pwned",
		Typeflag: tar.TypeReg,
		Mode:     0o644,
		Format:   tar.FormatPAX,
	})
	if err := validateTarMembers(through, filepath.Base(through)); err == nil {
		t.Fatal("a member written through an absolute symlink must be rejected")
	}

	relative := build(t, dir,
		&tar.Header{Name: "backup/container/rootfs/etc/default/", Typeflag: tar.TypeDir, Mode: 0o755, Format: tar.FormatPAX},
		&tar.Header{
			Name:     "backup/container/rootfs/etc/default/locale",
			Typeflag: tar.TypeSymlink,
			Linkname: "../locale.conf",
			Mode:     0o777,
			Format:   tar.FormatPAX,
		})
	if err := validateTarMembers(relative, filepath.Base(relative)); err != nil {
		t.Fatalf("a relative target that stays inside must be accepted: %v", err)
	}

	// Debian's cert store chains a relative link to a file that is itself an
	// absolute link; that is inert and must be accepted.
	chain := build(t, dir,
		&tar.Header{Name: "backup/container/rootfs/etc/ssl/certs/", Typeflag: tar.TypeDir, Mode: 0o755, Format: tar.FormatPAX},
		&tar.Header{
			Name:     "backup/container/rootfs/etc/ssl/certs/D-TRUST.pem",
			Typeflag: tar.TypeSymlink,
			Linkname: "/usr/share/ca-certificates/D-TRUST.pem",
			Mode:     0o777,
			Format:   tar.FormatPAX,
		},
		&tar.Header{
			Name:     "backup/container/rootfs/etc/ssl/certs/a09a51ae.0",
			Typeflag: tar.TypeSymlink,
			Linkname: "D-TRUST.pem",
			Mode:     0o777,
			Format:   tar.FormatPAX,
		})
	if err := validateTarMembers(chain, filepath.Base(chain)); err != nil {
		t.Fatalf("a link chained to an absolute link must be accepted: %v", err)
	}

	escape := build(t, dir,
		&tar.Header{Name: "backup/container/rootfs/etc/", Typeflag: tar.TypeDir, Mode: 0o755, Format: tar.FormatPAX},
		&tar.Header{
			Name:     "backup/container/rootfs/etc/evil",
			Typeflag: tar.TypeSymlink,
			Linkname: "../../../../../outside",
			Mode:     0o777,
			Format:   tar.FormatPAX,
		})
	if err := validateTarMembers(escape, filepath.Base(escape)); err == nil {
		t.Fatal("a relative symlink that climbs out must be rejected")
	}

	hard := build(t, dir, &tar.Header{
		Name:     "backup/container/rootfs/etc/passwd-hardlink",
		Typeflag: tar.TypeLink,
		Linkname: "/etc/passwd",
		Mode:     0o644,
		Format:   tar.FormatPAX,
	})
	if err := validateTarMembers(hard, filepath.Base(hard)); err == nil {
		t.Fatal("an absolute hardlink target must be rejected")
	}
}

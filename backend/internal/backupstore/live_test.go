package backupstore

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"webkvm/internal/libvirtbackup"
	"webkvm/internal/models"
)

type fakeLive struct {
	internal []string
	err      error
	disks    []libvirtbackup.LiveDisk
	removed  bool
	flat     []string
}

func (f *fakeLive) InternalSnapshots(context.Context, string, string) ([]string, error) {
	return f.internal, nil
}

func (f *fakeLive) Copy(_ context.Context, _ string, disks []libvirtbackup.LiveDisk, _ string, quiesce func(func() error) error) (map[string]string, func(), error) {
	f.disks = disks
	paths := map[string]string{}
	for _, d := range disks {
		p := filepath.Join(filepath.Dir(d.Source), ".copy-"+filepath.Base(d.Source))
		if err := os.WriteFile(p, []byte("one instant"), 0o600); err != nil {
			return nil, nil, err
		}
		paths[d.Source] = p
	}
	return paths, func() {
		f.removed = true
		for _, p := range paths {
			_ = os.Remove(p)
		}
	}, errors.Join(quiesce(func() error { return nil }), f.err)
}

func (f *fakeLive) Flatten(_ context.Context, _, source, format, dir, _ string, _ bool) (string, error) {
	p := filepath.Join(dir, ".flat-"+filepath.Base(source))
	f.flat = append(f.flat, p)
	return p, os.WriteFile(p, []byte("merged "+format), 0o600)
}

func liveRunner(t *testing.T, state models.VMState, live *fakeLive, snaps []SnapshotBackup) (*Runner, Target, string) {
	t.Helper()
	dir := t.TempDir()
	disk := filepath.Join(dir, "web.qcow2")
	if err := os.WriteFile(disk, []byte("being written"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, s := range snaps {
		if s.VolumePath != "" {
			if err := os.WriteFile(s.VolumePath, []byte(s.Name), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	store := newRetentionTestStore(t, dir)
	target, err := store.CreateTarget("local", filepath.Join(t.TempDir(), "backup"), TargetLocal, "all", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runner{
		store: store, dataDir: dir, logger: discardLogger(),
		config: func() BackupConfig { return BackupConfig{} },
		vms: stubVMSource([]models.VM{{ID: "vm-1", State: state, Disks: []models.DiskInfo{
			{Device: "disk", Target: "vda", Source: disk}}}}),
		xmlSource: func(string) (string, error) {
			return "<domain><devices><disk device='disk'><driver type='qcow2'/><source file='" + disk + "'/></disk></devices></domain>", nil
		},
		snapSource: func(string) (SnapshotSet, error) { return SnapshotSet{Snapshots: snaps}, nil },
	}
	r.SetLiveCopier(live, nil)
	return r, target, disk
}

func TestRunningVMIsArchivedFromACopy(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base.qcow2")
	overlay := filepath.Join(t.TempDir(), "web.antes")
	for _, tc := range []struct {
		name     string
		state    models.VMState
		internal []string
		snaps    []SnapshotBackup
		content  string
		has, not []string
		chain    bool
		notes    int
	}{
		{name: "base image only", state: models.VMStateRunning, content: "one instant",
			snaps: []SnapshotBackup{{Name: "_base", VolumePath: base}}, not: []string{"snapshots/_base/base.qcow2"}},
		{name: "external snapshots", state: models.VMStatePaused, content: "one instant", chain: true,
			snaps: []SnapshotBackup{{Name: "_base", VolumePath: base}, {Name: "antes", DomainSnapshotXML: "<x/>", VolumePath: overlay}},
			has:   []string{"snapshots/_base/base.qcow2", "snapshots/antes/web.antes"}},
		{name: "snapshot with memory", state: models.VMStateRunning, content: "one instant", internal: []string{"memoria"}, notes: 1,
			snaps: []SnapshotBackup{{Name: "_base", VolumePath: base}, {Name: "memoria", DomainSnapshotXML: "<x/>"}},
			not:   []string{"snapshots/_base/base.qcow2", "snapshots/memoria.xml"}},
		{name: "shut off", state: models.VMStateShutoff, content: "being written", internal: []string{"memoria"},
			snaps: []SnapshotBackup{{Name: "_base", VolumePath: base}, {Name: "memoria", DomainSnapshotXML: "<x/>"}},
			has:   []string{"snapshots/_base/base.qcow2", "snapshots/memoria.xml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := &fakeLive{internal: tc.internal}
			r, target, disk := liveRunner(t, tc.state, live, tc.snaps)
			job, err := r.RunOnce(context.Background(), target.ID, "")
			if err != nil || job.Status != "success" {
				t.Fatalf("job %+v, %v", job, err)
			}
			tgt, _ := r.store.GetTarget(target.ID)
			archive := filepath.Join(tgt.Path, job.Files[0].Filename)
			verifyPhaseIIArchiveContains(t, archive, append(tc.has, "disks/web.qcow2"))
			verifyPhaseIIArchiveExcludes(t, archive, tc.not)
			if got := readArchiveMember(t, archive, "disks/web.qcow2"); got != tc.content {
				t.Errorf("disk = %q, want %q", got, tc.content)
			}
			if off := tc.state == models.VMStateShutoff; off != (live.disks == nil) || !off && !live.removed {
				t.Errorf("copied %v, removed %v", live.disks, live.removed)
			}
			if live.disks != nil && (live.disks[0].KeepBacking != tc.chain || live.disks[0].Format != "qcow2" || live.disks[0].Device != "vda") {
				t.Errorf("disk: %+v", live.disks[0])
			}
			stored, _ := r.store.GetJob(job.ID)
			if len(stored.Notes) != tc.notes || tc.notes > 0 && (stored.Notes[0].Code != "snapshots_omitted" || stored.Notes[0].Detail != "memoria") {
				t.Errorf("notes: %+v", stored.Notes)
			}
			if _, err := os.Stat(disk); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestRunningVMIsNotArchivedWithoutACopy(t *testing.T) {
	live := &fakeLive{err: libvirtbackup.ErrNoSpace}
	r, target, _ := liveRunner(t, models.VMStateRunning, live, nil)
	job, err := r.RunOnce(context.Background(), target.ID, "")
	if !errors.Is(err, libvirtbackup.ErrNoSpace) || job.Status != "error" || !live.removed {
		t.Fatalf("job %+v, %v", job, err)
	}
	tgt, _ := r.store.GetTarget(target.ID)
	left, _ := os.ReadDir(tgt.Path)
	for _, e := range left {
		if strings.Contains(e.Name(), "vm-1") {
			t.Errorf("left an archive behind: %s", e.Name())
		}
	}
}

func readArchiveMember(t *testing.T, path, name string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := zstd.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	for tr := tar.NewReader(z); ; {
		h, err := tr.Next()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if h.Name == name {
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	}
}

// The archive carries one chain. Layers it has no place for go in merged.
func TestArchiveMergesTheLayersItCannotCarry(t *testing.T) {
	for _, state := range []models.VMState{models.VMStateShutoff, models.VMStateRunning} {
		live := &fakeLive{}
		r, target, disk := liveRunner(t, state, live, nil)
		mid := filepath.Join(filepath.Dir(disk), "before.qcow2")
		if err := os.WriteFile(mid, []byte("only the changes"), 0o600); err != nil {
			t.Fatal(err)
		}
		run := func(set SnapshotSet) (Job, string) {
			t.Helper()
			r.snapSource = func(string) (SnapshotSet, error) { return set, nil }
			job, err := r.RunOnce(context.Background(), target.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			tgt, _ := r.store.GetTarget(target.ID)
			stored, _ := r.store.GetJob(job.ID)
			return stored, filepath.Join(tgt.Path, job.Files[0].Filename)
		}
		_, archive := run(SnapshotSet{Snapshots: []SnapshotBackup{
			{Name: "_base", VolumePath: mid, Flatten: "qcow2"}, {Name: "s1", DomainSnapshotXML: "<x/>"}}})
		if got := readArchiveMember(t, archive, "snapshots/_base/before.qcow2"); got != "merged qcow2" {
			t.Errorf("%s: base = %q", state, got)
		}
		job, archive := run(SnapshotSet{Omitted: []string{"s1", "s2"}, FlattenDisks: []string{disk}})
		want := "merged qcow2"
		if state == models.VMStateRunning {
			want = "one instant" // QEMU's copy has all the layers already
		}
		if got := readArchiveMember(t, archive, "disks/web.qcow2"); got != want {
			t.Errorf("%s: disk = %q, want %q", state, got, want)
		}
		if len(job.Notes) != 1 || job.Notes[0].Code != "snapshots_unsupported" || job.Notes[0].Detail != "s1, s2" {
			t.Errorf("%s: notes %+v", state, job.Notes)
		}
		for _, p := range live.flat {
			if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: left %s behind", state, p)
			}
		}
	}
}

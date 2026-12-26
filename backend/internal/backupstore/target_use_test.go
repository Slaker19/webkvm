package backupstore

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webkvm/internal/netfile"

	"golang.org/x/sys/unix"
)

func TestTargetInUseCannotChange(t *testing.T) {
	s := newRetentionTestStore(t, t.TempDir())
	tgt, err := s.CreateTarget("disk", filepath.Join(t.TempDir(), "copies"), TargetLocal, "all", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, first, err := s.UseTarget(tgt.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := s.UseTarget(tgt.ID) // two restores at once
	if err != nil {
		t.Fatal(err)
	}
	s.LockTarget(tgt.ID)() // and a backup
	first()
	first() // twice does no harm
	if err := s.DeleteTarget(tgt.ID); !errors.Is(err, ErrTargetBusy) {
		t.Errorf("deleted while something reads it: %v", err)
	}
	second()
	unlock := s.LockTarget(tgt.ID)
	if err := s.DeleteTarget(tgt.ID); !errors.Is(err, ErrTargetBusy) {
		t.Errorf("deleted during a backup: %v", err)
	}
	unlock()
	if err := s.DeleteTarget(tgt.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.UseTarget(tgt.ID); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("deleted target: %v", err)
	}
}

func TestQueuedRunUsesTheTargetAsItIsNow(t *testing.T) {
	r, tgt := regressionRun(t, nil, nil)
	job, err := r.store.RecordJob(Job{TargetID: tgt.ID, Status: "running"})
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(t.TempDir(), "moved")
	r.store.targets[tgt.ID].Path = moved
	if job, err = r.runJob(context.Background(), tgt, job, ""); err != nil {
		t.Fatal(err)
	}
	if files, _ := filepath.Glob(filepath.Join(moved, "webkvm-*")); len(files) != 1 || job.Status != "success" {
		t.Errorf("%s in the new folder: %v", job.Status, files)
	}

	delete(r.store.targets, tgt.ID)
	if job, err = r.runJob(context.Background(), tgt, job, ""); !errors.Is(err, ErrTargetNotFound) || job.Status != "error" || job.EndedAt.IsZero() {
		t.Errorf("target deleted before the run: %v, %+v", err, job)
	}
}

// answer replaces the server behind every share.
func answer(t *testing.T, f func(path string) (int64, error)) {
	t.Helper()
	before := statShare
	statShare = func(path string, _ time.Duration) (i netfile.Info, err error) {
		i.Type, err = f(path)
		return i, err
	}
	t.Cleanup(func() { statShare = before })
}

func TestShareReady(t *testing.T) {
	nas := Target{ID: "t", Type: TargetNFS, Path: filepath.Join(t.TempDir(), "nas")}
	for name, c := range map[string]struct {
		kind int64
		err  error
		want string // "" when it can be used
	}{
		"nfs":          {unix.NFS_SUPER_MAGIC, nil, ""},
		"smb":          {unix.SMB2_SUPER_MAGIC, nil, ""},
		"local folder": {unix.EXT4_SUPER_MAGIC, nil, "first"},
		"no folder":    {0, &fs.PathError{Op: "statfs", Err: unix.ENOENT}, "first"},
		"broken":       {0, unix.ESTALE, "stale"},
		"server off":   {0, netfile.ErrNoAnswer, "does not answer"},
	} {
		answer(t, func(string) (int64, error) { return c.kind, c.err })
		err := nas.shareReady(time.Second)
		if c.want == "" && err != nil || c.want != "" && (!errors.Is(err, ErrShareDown) || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	answer(t, func(string) (int64, error) { return unix.EXT4_SUPER_MAGIC, nil })
	if err := (Target{Type: TargetLocal, Path: nas.Path}).shareReady(0); err != nil {
		t.Errorf("a local folder is not a share: %v", err)
	}
}

// Deleting a copy from the panel waited for hours during a run.
func TestTryLockTargetGivesUpDuringARun(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	before := lockPatience
	lockPatience = 100 * time.Millisecond
	t.Cleanup(func() { lockPatience = before })
	unlock := s.LockTarget("default")
	if _, err := s.TryLockTarget("default"); !errors.Is(err, ErrTargetBusy) {
		t.Fatalf("during a run: %v", err)
	}
	if _, err := s.RemoveBackupRun(Target{ID: "default"}, "x"); !errors.Is(err, ErrTargetBusy) {
		t.Fatalf("delete during a run: %v", err)
	}
	unlock()
	free, err := s.TryLockTarget("default")
	if err != nil {
		t.Fatal(err)
	}
	free()
	if undo, ok := s.tryChangeTarget("default"); !ok {
		t.Fatal("the attempts that gave up still hold the target")
	} else {
		undo()
	}
}

// Editing a target whose server is off looked at its folder and blocked every
// backup.
func TestTargetOfADeadServer(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, dead := t.TempDir(), t.TempDir()
	tgt, err := s.CreateTargetOpts("copies", dir, TargetLocal, "", nil, TargetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	before := statShare
	statShare = func(string, time.Duration) (netfile.Info, error) { return netfile.Info{}, netfile.ErrNoAnswer }
	t.Cleanup(func() { statShare = before })
	name, kind := "renamed", TargetLocal
	if got, err := s.UpdateTarget(tgt.ID, &name, &dir, &kind, nil, nil, nil, nil); err != nil || got.Name != name || got.Path != dir {
		t.Fatalf("rename: %+v %v", got, err)
	}
	if _, err := s.UpdateTarget(tgt.ID, nil, &dead, nil, nil, nil, nil, nil); !errors.Is(err, ErrShareDown) {
		t.Fatalf("move to a dead server: %v", err)
	}
	if _, err := s.CreateTargetOpts("other", dead, TargetLocal, "", nil, TargetOptions{}); !errors.Is(err, ErrShareDown) {
		t.Fatalf("create on a dead server: %v", err)
	}
	if got, _ := s.GetTarget(tgt.ID); got.Path != dir {
		t.Fatalf("path changed to %s", got.Path)
	}
	got, _ := s.GetTarget(tgt.ID)
	got.Retention.KeepLast = 1
	if _, _, err := s.UseTarget(tgt.ID); !errors.Is(err, ErrShareDown) {
		t.Fatalf("read: %v", err)
	}
}

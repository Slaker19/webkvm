package backupstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webkvm/internal/backupcrypt"
	"webkvm/internal/models"
)

const testPassphrase = "a long passphrase"

func encHarness(t *testing.T, passphrase string) (*Store, *Runner, Target, string) {
	t.Helper()
	dir := t.TempDir()
	dest := filepath.Join(t.TempDir(), "dest")
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	tgt, err := s.CreateTargetOpts("enc", dest, TargetLocal, "all", nil, TargetOptions{EncryptionKey: passphrase})
	if err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(dir, "vm.raw")
	if err := os.WriteFile(disk, []byte(strings.Repeat("disk contents ", 9000)), 0o600); err != nil {
		t.Fatal(err)
	}
	vms := stubVMSource([]models.VM{{ID: "web", Disks: []models.DiskInfo{{Device: "disk", Source: disk, Target: "vda"}}}})
	r := NewRunnerWithConfig(s, dir, func() BackupConfig { return BackupConfig{MaxFileSizeMB: 100} }, vms, nil, nil, nil, discardLogger())
	tgt, _ = s.GetTarget(tgt.ID)
	return s, r, tgt, dir
}

func runOnce(t *testing.T, r *Runner, tgt Target) Job {
	t.Helper()
	job, err := r.RunOnce(t.Context(), tgt.ID, "")
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	return job
}

func TestEncryptedRunRoundTrip(t *testing.T) {
	s, r, tgt, dir := encHarness(t, testPassphrase)
	if !tgt.Encrypted {
		t.Fatal("the target must report that it encrypts")
	}
	job := runOnce(t, r, tgt)
	if len(job.Files) != 2 {
		t.Fatalf("files = %+v", job.Files)
	}
	paths := []string{filepath.Join(tgt.Path, configGlobalRel)}
	for _, f := range job.Files {
		p := filepath.Join(tgt.Path, f.Filename)
		if fi, err := os.Stat(p); err != nil || fi.Size() != f.Size {
			t.Fatalf("%s: recorded %d bytes, on disk %v (%v)", f.Filename, f.Size, fi.Size(), err)
		}
		paths = append(paths, p)
	}
	for _, p := range paths { // the "latest configuration" copy included
		rc, encrypted, err := backupcrypt.Open(p, testPassphrase)
		if err != nil || !encrypted {
			t.Fatalf("%s: encrypted=%v err=%v", p, encrypted, err)
		}
		rc.Close()
	}

	res, err := s.RestoreIndexedRun(t.Context(), tgt, job.RunSuffix, dir, nil)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(res.Destination, "web", "disks", "vm.raw"))
	if err != nil || !strings.HasPrefix(string(got), "disk contents ") || len(got) != 9000*14 {
		t.Fatalf("restored disk: %d bytes, %v", len(got), err)
	}

	// The importers get a file in the clear, and it does not stay behind.
	var vm string
	for _, f := range job.Files {
		if f.Kind == "vm" {
			vm = f.Filename
		}
	}
	plain, cleanup, err := PlainArchive(tgt, filepath.Join(tgt.Path, vm), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckRestoreArchive(plain, vm); err != nil {
		t.Fatalf("plain archive: %v", err)
	}
	cleanup()
	if _, err := os.Stat(plain); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the decrypted copy was not removed")
	}
}

func TestPassphraseChangesKeepOldArchives(t *testing.T) {
	s, r, tgt, dir := encHarness(t, testPassphrase)
	first := runOnce(t, r, tgt)

	update := func(o TargetOptions) Target {
		t.Helper()
		if _, err := s.UpdateTarget(tgt.ID, nil, nil, nil, nil, nil, nil, &o); err != nil {
			t.Fatal(err)
		}
		// What counts is what survives a restart.
		again, err := New(dir)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := again.GetTarget(tgt.ID)
		return got
	}
	restore := func(tgt Target, job Job) error {
		_, err := s.RestoreIndexedRun(t.Context(), tgt, job.RunSuffix, dir, nil)
		return err
	}

	changed := update(TargetOptions{EncryptionKey: "another long passphrase"})
	if err := restore(changed, first); err != nil {
		t.Fatalf("archive from before the change: %v", err)
	}
	if got := update(TargetOptions{Host: ""}); got.Secret.EncryptionKey != "another long passphrase" {
		t.Fatal("an unrelated edit dropped the passphrase")
	}
	if got := update(TargetOptions{ClearSecret: true}); !got.Encrypted {
		t.Fatal("clearing the credentials must not switch encryption off")
	}
	off := update(TargetOptions{ClearEncryption: true})
	if off.Encrypted {
		t.Fatal("encryption still on")
	}
	if err := restore(off, first); err != nil {
		t.Fatalf("encrypted archive after switching encryption off: %v", err)
	}
	plainRun := runOnce(t, r, off)
	if err := restore(off, plainRun); err != nil {
		t.Fatalf("plain archive: %v", err)
	}

	stranger := tgt
	stranger.Secret = TargetSecret{}
	if err := restore(stranger, first); !errors.Is(err, backupcrypt.ErrNoPassphrase) {
		t.Fatalf("without passphrase: %v", err)
	}
	stranger.Secret.EncryptionKey = "not the passphrase"
	if err := restore(stranger, first); !errors.Is(err, backupcrypt.ErrPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
}

func TestShortPassphraseRefused(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTargetOpts("x", t.TempDir(), TargetLocal, "all", nil, TargetOptions{EncryptionKey: "short"}); err == nil {
		t.Fatal("a short passphrase must be refused")
	}
}

func TestIncrementalFallsBackWhenEncrypted(t *testing.T) {
	s, r, tgt, _ := encHarness(t, testPassphrase)
	r.beginBackup = func(context.Context, string, string, string, func(func() error) error) error {
		t.Fatal("libvirt would write in the clear")
		return nil
	}
	sc, err := s.CreateSchedule("nightly", "0 3 * * *", tgt.ID, "incremental")
	if err != nil {
		t.Fatal(err)
	}
	job, err := r.RunOnce(t.Context(), tgt.ID, sc.ID)
	if err != nil || job.Mode != "full" {
		t.Fatalf("mode = %q, err = %v", job.Mode, err)
	}
}

func TestStagingOfADeadProcessIsRemoved(t *testing.T) {
	dir := t.TempDir()
	stale, live := filepath.Join(dir, stagingName, "t1-ab"), filepath.Join(dir, stagingName, "t1-plain-cd")
	for _, d := range []string{stale, live} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "disk"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := processStart.Add(-time.Minute)
	if err := os.Chtimes(stale, before, before); err != nil {
		t.Fatal(err)
	}
	removeStaging(dir)
	if _, err := os.Stat(stale); err == nil {
		t.Error("the copy of a dead process stays")
	}
	if _, err := os.Stat(live); err != nil {
		t.Error("removed a directory of this process")
	}
}

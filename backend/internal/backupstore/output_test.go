package backupstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupOutputExclusiveInsideOpenedDirectory(t *testing.T) {
	parent := t.TempDir()
	dest := filepath.Join(parent, "dest")
	dir, err := openBackupOutputDir(dest, parent)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()

	// The open directory should remain usable after a rename.
	moved := filepath.Join(parent, "moved")
	if err := os.Rename(dest, moved); err != nil {
		t.Fatal(err)
	}
	name := backupArchiveName("host", "time", "suffix", "config.tar.zst")
	f, err := dir.create(name, os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(moved, name)); err != nil {
		t.Fatal(err)
	}
	if f, err := dir.create(name, os.O_WRONLY); !errors.Is(err, os.ErrExist) {
		if f != nil {
			_ = f.Close()
		}
		t.Fatalf("second create: got %v, want os.ErrExist", err)
	}
}

func TestBackupOutputConfigDirectoryDoesNotFollowSymlinks(t *testing.T) {
	dest := t.TempDir()
	dir, err := openBackupOutputDir(dest, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()

	if err := os.Symlink(t.TempDir(), filepath.Join(dest, "config")); err != nil {
		t.Fatal(err)
	}
	if configDir, err := dir.openOrMakeDir("config"); err == nil {
		_ = configDir.Close()
		t.Fatal("opened a symlink as the config directory")
	}
}

func TestIncrementalBackupWritesLatestConfig(t *testing.T) {
	dest := t.TempDir()
	r := &Runner{
		dataDir: t.TempDir(),
		config:  func() BackupConfig { return BackupConfig{} },
		vms:     stubVMSource(nil),
		logger:  discardLogger(),
	}
	target := Target{ID: "t1", Path: dest, VMFilter: "all"}
	files, size, err := r.writeIncrementalBackup(context.Background(), target, dest, Job{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Kind != "config" {
		t.Fatalf("expected one config file, got %+v", files)
	}
	archive, err := os.ReadFile(filepath.Join(dest, files[0].Filename))
	if err != nil {
		t.Fatal(err)
	}
	latest, err := os.ReadFile(filepath.Join(dest, configGlobalRel))
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(archive)) != size || size == 0 || string(latest) != string(archive) {
		t.Fatal("latest config did not match the run archive")
	}
}

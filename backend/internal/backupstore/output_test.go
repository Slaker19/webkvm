package backupstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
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

func TestArchiveHasItsNameOnlyWhenItIsWhole(t *testing.T) {
	dest := t.TempDir()
	dir, err := openBackupOutputDir(dest, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	names := func() (out []string) {
		entries, err := os.ReadDir(dest)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}
	write := func(name string) *archiveFile {
		t.Helper()
		f, err := dir.newArchive(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte("half")); err != nil {
			t.Fatal(err)
		}
		if listed, err := ListBackupsOnTarget(Target{Type: TargetLocal, Path: dest}); err != nil || len(listed) != 0 {
			t.Errorf("an unfinished archive is listed: %v, %v", listed, err)
		}
		return f
	}

	write("a.tar.zst").discard()
	if got := names(); len(got) != 0 {
		t.Errorf("a failed archive left %v", got)
	}
	if err := write("b.tar.zst").publish(); err != nil {
		t.Fatal(err)
	}
	if got := names(); len(got) != 1 || got[0] != "b.tar.zst" {
		t.Errorf("got %v", got)
	}
}

func TestPartialsOfInterruptedRunsAreRemoved(t *testing.T) {
	dest := t.TempDir()
	dir, err := openBackupOutputDir(dest, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	const rest = "-20261224T070421.700205807Z-dac7a3bad6aa-vm.tar.zst"
	old := time.Now().Add(-2 * time.Hour)
	for name, keep := range map[string]bool{
		".webkvm-web" + rest + ".partial":   false,
		".webkvm-web-2" + rest + ".partial": true, // of another host
		"webkvm-web" + rest:                 true, // a backup
		".webkvm-notes.partial":             true, // not ours
	} {
		path := filepath.Join(dest, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		dir.removePartials("web")
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s is recent and was removed", name)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		dir.removePartials("web")
		if _, err := os.Stat(path); (err == nil) != keep {
			t.Errorf("%s: kept = %v, want %v", name, err == nil, keep)
		}
	}
}

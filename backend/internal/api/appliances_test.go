package api

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestMoveFile(t *testing.T) {
	for _, test := range []struct {
		name        string
		crossDevice bool
	}{
		{name: "same filesystem"},
		{name: "cross filesystem", crossDevice: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			srcDir, dstDir := t.TempDir(), t.TempDir()
			if test.crossDevice {
				var err error
				dstDir, err = os.MkdirTemp("/dev/shm", "webkvm-appliance-test-")
				if err != nil {
					t.Skipf("second filesystem unavailable: %v", err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(dstDir) })
				var srcFS, dstFS syscall.Stat_t
				if syscall.Stat(srcDir, &srcFS) != nil || syscall.Stat(dstDir, &dstFS) != nil || srcFS.Dev == dstFS.Dev {
					t.Skip("source and destination must be on different filesystems")
				}
			}

			src := filepath.Join(srcDir, "source.qcow2")
			dst := filepath.Join(dstDir, "disk.qcow2")
			write := func(path, content string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			check := func(path, want string) {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil || string(data) != want {
					t.Fatalf("read %s = %q, %v; want %q", path, data, err, want)
				}
			}

			write(src, "appliance image")
			write(dst, "existing volume")
			if published, err := moveFile(src, dst); !errors.Is(err, os.ErrExist) {
				if published != nil {
					_ = published.Close()
				}
				t.Fatalf("occupied destination: got %v, want already exists", err)
			}
			check(dst, "existing volume")
			check(src, "appliance image")

			if err := os.Remove(dst); err != nil {
				t.Fatal(err)
			}
			published, err := moveFile(src, dst)
			if err != nil {
				t.Fatal(err)
			}
			defer published.Close()
			check(dst, "appliance image")
			if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("source should be removed after publication: %v", err)
			}
			entries, err := os.ReadDir(dstDir)
			if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(dst) {
				t.Fatalf("unexpected pool contents after publication: %v, %v", entries, err)
			}
			if !ownsPublishedImage(published, dst) {
				t.Fatal("published disk should belong to the job")
			}
			if err := os.Remove(dst); err != nil {
				t.Fatal(err)
			}
			write(dst, "replacement volume")
			if ownsPublishedImage(published, dst) {
				t.Fatal("replacement volume must not qualify for rollback")
			}
		})
	}
}

// TestPoolStateUsable pins the cross-backend vocabulary. libvirt calls a
// healthy pool "active" and Incus calls it "created"; an earlier literal
// comparison against "active" refused every working Incus pool with
// "storage pool is not active", which no operator could have acted on.
func TestPoolStateUsable(t *testing.T) {
	for state, want := range map[string]bool{
		"active":     true,
		"created":    true,
		"ACTIVE":     true,
		"  created ": true,
		"inactive":   false,
		"pending":    false,
		"errored":    false,
		"unknown":    false,
		"":           false,
	} {
		if got := poolStateUsable(state); got != want {
			t.Errorf("poolStateUsable(%q) = %v, want %v", state, got, want)
		}
	}
}

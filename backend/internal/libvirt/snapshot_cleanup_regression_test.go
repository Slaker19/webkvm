package libvirt

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"webkvm/internal/models"
)

func TestSnapshotLeafError(t *testing.T) {
	if err := snapshotLeafError(0); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(snapshotLeafError(1), ErrSnapshotHasChildren) {
		t.Fatal("snapshot with children was not rejected")
	}
}

func TestSnapshotVolumeRequiresExplicitFlag(t *testing.T) {
	v := models.StorageVolume{Path: "/pool/vm.snap", IsSnapshot: true}
	ref := models.DiskVolumeRef{Source: v.Path}
	if vmDiskVolumeAllowed(v, ref) {
		t.Fatal("ordinary disk reference accepted snapshot")
	}
	ref.Snapshot = true
	if !vmDiskVolumeAllowed(v, ref) {
		t.Fatal("explicit snapshot reference rejected")
	}
	ref.Source = "/pool/other"
	if vmDiskVolumeAllowed(v, ref) {
		t.Fatal("mismatched path accepted")
	}
}

func TestImportDiskCleanup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vm.qcow2")
	other := filepath.Join(dir, "other.qcow2")
	for _, file := range []string{path, other} {
		if err := os.WriteFile(file, []byte("disk"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	removeImportedDisks(map[string]string{"disks/vm": path})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("imported disk remains: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("unrelated disk removed: %v", err)
	}
}

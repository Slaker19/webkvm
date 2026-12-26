package libvirt

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"libvirt.org/go/libvirt"

	"webkvm/internal/models"
)

func TestSnapshotDeleteError(t *testing.T) {
	unsupported := libvirt.Error{Code: libvirt.ERR_CONFIG_UNSUPPORTED, Message: "not supported"}
	if !errors.Is(snapshotDeleteError(unsupported, 1, ""), ErrSnapshotHasChildren) {
		t.Fatal("a snapshot libvirt cannot remove from under others must say so")
	}
	if errors.Is(snapshotDeleteError(unsupported, 0, ""), ErrSnapshotHasChildren) {
		t.Fatal("no newer snapshots to blame")
	}
	failed := libvirt.Error{Code: libvirt.ERR_INTERNAL_ERROR}
	if errors.Is(snapshotDeleteError(failed, 1, ""), ErrSnapshotHasChildren) || errors.Is(snapshotDeleteError(failed, 1, "s1"), ErrSnapshotParentFirst) {
		t.Fatal("an unrelated failure must keep its reason")
	}
	// Over a snapshot made with the VM off, that one goes first, also when
	// there are newer ones.
	over := libvirt.Error{Code: libvirt.ERR_OPERATION_UNSUPPORTED}
	for children := range 2 {
		if err := snapshotDeleteError(over, children, "s1"); !errors.Is(err, ErrSnapshotParentFirst) || !strings.HasSuffix(err.Error(), ": s1") {
			t.Fatalf("%d newer: %v", children, err)
		}
	}
}

func TestSnapshotOverlays(t *testing.T) {
	got, err := snapshotOverlays(`<domainsnapshot><disks>
<disk name='vda' snapshot='external' type='file'><source file='/p/vm.one'/></disk>
<disk name='vdb' snapshot='internal'/><disk name='vdc' snapshot='no'/></disks>
<revertDisks><disk name='vda' snapshot='external'><source file='/p/vm.123'/></disk></revertDisks></domainsnapshot>`)
	if err != nil || !slices.Equal(got, []string{"/p/vm.one", "/p/vm.123"}) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestOverlayDependents(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	create := func(name, backing string) {
		args := []string{"create", "-q", "-f", "qcow2"}
		if backing != "" {
			args = append(args, "-F", "qcow2", "-b", at(backing))
		}
		if backing == "" {
			args = append(args, at(name), "1M")
		} else {
			args = append(args, at(name))
		}
		if out, err := exec.Command("qemu-img", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	// cloud <- vm <- vm.one <- vm.two, and another VM on the same cloud image.
	create("cloud", "")
	create("other", "cloud")
	create("vm", "cloud")
	create("vm.one", "vm")
	create("vm.two", "vm.one")
	check := func(overlay string) error {
		return overlayDependents([]string{at(overlay)}, []string{at("vm.two")}, func(images ...string) ([]string, error) {
			return backingDependentPaths([]string{dir}, images...)
		})
	}
	for _, o := range []string{"vm.one", "vm.two", "gone"} {
		if err := check(o); err != nil {
			t.Fatalf("%s: %v", o, err)
		}
	}
	// A clone of the first state: merging vm.one into vm would corrupt it.
	create("clone", "vm")
	if err := check("vm.one"); !errors.Is(err, ErrVolumeHasDependents) || !strings.Contains(err.Error(), "clone") {
		t.Fatalf("merged under a linked clone: %v", err)
	}
	if err := check("vm.two"); err != nil {
		t.Fatalf("vm.two does not touch the clone: %v", err)
	}
	create("clone2", "vm.two")
	if err := check("vm.two"); !errors.Is(err, ErrVolumeHasDependents) {
		t.Fatalf("removed the image under a linked clone: %v", err)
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

package libvirt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webkvm/internal/models"

	lv "libvirt.org/go/libvirt"
)

// testHost connects with a libvirt test driver of its own: what the test does is
// not seen by the others.
func testHost(t *testing.T) *Connector {
	t.Helper()
	node := filepath.Join(t.TempDir(), "node.xml")
	if err := os.WriteFile(node, []byte("<node/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := lv.NewConnect("test://" + node)
	if err != nil {
		t.Skipf("libvirt test driver unavailable: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return &Connector{conn: conn, uri: "test://" + node}
}

// testVM defines a VM that is off, with a qcow2 disk per name, in the pool
// "vms" of a connection of its own.
func testVM(t *testing.T, disks ...string) (c *Connector, dom *lv.Domain, dir string) {
	t.Helper()
	c = testHost(t)
	dir = diskPool(t, c, "vms")
	var devices strings.Builder
	for i, name := range disks {
		path := filepath.Join(dir, name)
		makeImage(t, path, "")
		fmt.Fprintf(&devices, `<disk type='file' device='disk'><driver name='qemu' type='qcow2'/>
			<source file='%s'/><target dev='vd%c' bus='virtio'/></disk>`, xmlEscape(path), 'a'+i)
	}
	return c, defineVM(t, c, "source", devices.String()), dir
}

func defineVM(t *testing.T, c *Connector, name, devices string) *lv.Domain {
	t.Helper()
	dom, err := c.conn.DomainDefineXML(`<domain type='test'><name>` + name + `</name><memory>8192</memory><vcpu>1</vcpu>
		<os><type>hvm</type></os><devices>` + devices + `</devices></domain>`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dom.Free() })
	return dom
}

func diskPool(t *testing.T, c *Connector, name string) string {
	t.Helper()
	dir := t.TempDir()
	pool, err := c.conn.StoragePoolCreateXML(fmt.Sprintf(
		`<pool type='dir'><name>%s</name><target><path>%s</path></target></pool>`, name, xmlEscape(dir)), 0)
	if err != nil {
		t.Fatal(err)
	}
	pool.Free()
	return dir
}

func TestDisksAreSharedOrOwned(t *testing.T) {
	c, dom, _ := testVM(t)
	ctx := t.Context()

	backup, err := c.ShareDisks(ctx, "source")
	if err != nil {
		t.Fatal(err)
	}
	export, err := c.ShareDisks(ctx, "source")
	if err != nil {
		t.Fatalf("two readers must fit: %v", err)
	}
	if release, err := c.startWithDisks(dom); err != nil {
		t.Fatalf("a VM may start while it is copied: %v", err)
	} else {
		release()
	}
	backup()
	if _, err := c.ownDisks(dom); !errors.Is(err, ErrDisksBusy) {
		t.Fatalf("changing disks that are being read: %v, want ErrDisksBusy", err)
	}
	export()

	release, err := c.ownDisks(dom)
	if err != nil {
		t.Fatalf("nobody uses the disks now: %v", err)
	}
	if _, err := c.startWithDisks(dom); !errors.Is(err, ErrDisksBusy) {
		t.Fatalf("starting a VM while its disks move: %v, want ErrDisksBusy", err)
	}
	if _, err := c.ownDisks(dom); !errors.Is(err, ErrDisksBusy) {
		t.Fatalf("two changes at once: %v, want ErrDisksBusy", err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := c.ShareDisks(short, "source"); !errors.Is(err, ErrDisksBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a reader that ran out of time: %v", err)
	}

	waiting := make(chan error, 1)
	go func() {
		release, err := c.ShareDisks(ctx, "source")
		if err == nil {
			release()
		}
		waiting <- err
	}()
	time.Sleep(20 * time.Millisecond)
	release()
	if err := <-waiting; err != nil {
		t.Fatalf("a reader waits for the change to end: %v", err)
	}

	if _, err := c.ShareDisks(ctx, "missing"); !errors.Is(err, ErrDomainNotFound) {
		t.Fatalf("a VM that does not exist: %v", err)
	}
}

func TestDisksOfOtherVMsAreFree(t *testing.T) {
	c, dom, _ := testVM(t)
	defineVM(t, c, "other", "")
	release, err := c.ownDisks(dom)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	other, err := c.ShareDisks(t.Context(), "other")
	if err != nil {
		t.Fatal(err)
	}
	other()
}

func TestBusyError(t *testing.T) {
	timedOut := lv.Error{Code: lv.ERR_OPERATION_TIMEOUT, Message: "cannot acquire state change lock"}
	if err := busyError(timedOut); !errors.Is(err, ErrDisksBusy) || !strings.Contains(err.Error(), "state change lock") {
		t.Errorf("a lock timeout = %v", err)
	}
	other := lv.Error{Code: lv.ERR_OPERATION_INVALID, Message: "domain is not running"}
	if err := busyError(other); errors.Is(err, ErrDisksBusy) {
		t.Errorf("another error was taken for a busy disk: %v", err)
	}
	if err := busyError(nil); err != nil {
		t.Errorf("busyError(nil) = %v", err)
	}
}

func TestCurrentVM(t *testing.T) {
	c, dom, _ := testVM(t)
	vm, ok, err := c.CurrentVM("source")
	if err != nil || !ok || vm.Name != "source" || vm.State != models.VMStateShutoff {
		t.Fatalf("CurrentVM = %+v, %v, %v", vm, ok, err)
	}
	if err := dom.Undefine(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := c.CurrentVM("source"); ok || err != nil {
		t.Fatalf("a deleted VM = %v, %v; want false and no error", ok, err)
	}
	c.conn.Close()
	c.conn, c.uri = nil, "test:///no-such-file"
	if _, ok, err := c.CurrentVM("source"); ok || err == nil {
		t.Fatalf("without libvirt = %v, %v; want an error", ok, err)
	}
}

func TestRunningASourceWouldDamageItsLinkedClones(t *testing.T) {
	c, dom, dir := testVM(t, "root.qcow2", "data.qcow2")
	clone := filepath.Join(diskPool(t, c, "clones"), "clone.qcow2")
	makeImage(t, clone, filepath.Join(dir, "data.qcow2"))
	on := true

	for name, try := range map[string]func() error{
		"start":     func() error { return c.StartDomain("source") },
		"autostart": func() error { return c.SetDomainAutostart("source", true) },
		"edit": func() error {
			_, err := c.UpdateDomain("source", models.UpdateVMRequest{Autostart: &on})
			return err
		},
	} {
		if err := try(); !errors.Is(err, ErrHasLinkedClones) || !strings.HasSuffix(err.Error(), ": clone.qcow2") {
			t.Errorf("%s: %v, want ErrHasLinkedClones naming the clone", name, err)
		}
	}
	if err := c.SetDomainAutostart("source", false); err != nil {
		t.Errorf("turning autostart off: %v", err)
	}

	// One that was already on does not stop the other settings from changing.
	if err := dom.SetAutostart(true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.UpdateDomain("source", models.UpdateVMRequest{Autostart: &on}); err != nil {
		t.Errorf("editing a VM whose autostart does not change: %v", err)
	}
	if _, err := c.CloneDomain("source", models.CloneVMRequest{Name: "another", Pool: "clones", Linked: true}); !errors.Is(err, ErrSourceAutostarts) {
		t.Errorf("linked clone of a VM that starts by itself: %v", err)
	}

	if err := os.Remove(clone); err != nil {
		t.Fatal(err)
	}
	if err := c.StartDomain("source"); err != nil {
		t.Errorf("start without clones: %v", err)
	}
}

// Seen from the panel of another node, where libvirt is all there is.
func TestLinkedClonesOfAnotherNode(t *testing.T) {
	c := testHost(t)
	dir := diskPool(t, c, "vms")
	pool, err := c.conn.LookupStoragePoolByName("vms")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Free() }()
	base := filepath.Join(dir, "base.qcow2")
	for name, backing := range map[string]string{"base.qcow2": "", "clone.qcow2": base, "free.qcow2": ""} {
		desc := "<volume><name>" + name + "</name><capacity>1048576</capacity><target><format type='qcow2'/></target>"
		if backing != "" {
			desc += "<backingStore><path>" + backing + "</path><format type='qcow2'/></backingStore>"
		}
		if _, err := pool.StorageVolCreateXML(desc+"</volume>", 0); err != nil {
			t.Fatal(err)
		}
	}
	define(t, c, "5f1e6c1c-0000-4000-8000-000000000001", "source", base, "/x/cloudinit/vm-1.iso")
	c.uri = "qemu+ssh://other/system"

	if err := c.StartDomain("source"); !errors.Is(err, ErrHasLinkedClones) || !strings.HasSuffix(err.Error(), ": clone.qcow2") {
		t.Errorf("start: %v, want ErrHasLinkedClones naming the clone", err)
	}
	if err := c.DeleteStorageVolume("vms", "base.qcow2"); !errors.Is(err, ErrVolumeInUse) {
		t.Errorf("delete the disk of a VM: %v, want ErrVolumeInUse", err)
	}
	undefine(t, c, "5f1e6c1c-0000-4000-8000-000000000001")
	if err := c.DeleteStorageVolume("vms", "base.qcow2"); !errors.Is(err, ErrVolumeHasDependents) {
		t.Errorf("delete the base of a clone: %v, want ErrVolumeHasDependents", err)
	}
	for _, name := range []string{"free.qcow2", "clone.qcow2", "base.qcow2"} {
		if err := c.DeleteStorageVolume("vms", name); err != nil {
			t.Errorf("delete %s: %v", name, err)
		}
	}
}

// A guest can write anything on a raw disk, such as the header of an image that is
// built on the disk of another VM.
func TestRawDiskCannotPoseAsAClone(t *testing.T) {
	c, _, dir := testVM(t, "victim.qcow2")
	fake := filepath.Join(dir, "guest.img")
	makeImage(t, fake, filepath.Join(dir, "victim.qcow2"))
	if err := c.StartDomain("source"); !errors.Is(err, ErrHasLinkedClones) {
		t.Fatalf("nobody has it as raw yet: %v", err)
	}
	defineVM(t, c, "guest", `<disk type='file' device='disk'><driver name='qemu' type='raw'/><source file='`+xmlEscape(fake)+`'/><target dev='vda'/></disk>`)
	if err := c.StartDomain("source"); err != nil {
		t.Errorf("a raw disk of another VM stops this one: %v", err)
	}
}

func TestLinkedCloneOfAVMThatStarts(t *testing.T) {
	c, dom, _ := testVM(t, "root.qcow2")
	diskPool(t, c, "clones")
	release, err := c.startWithDisks(dom)
	if err != nil {
		t.Fatal(err)
	}
	clone := func() error {
		_, err := c.CloneDomain("source", models.CloneVMRequest{Name: "clone", Pool: "clones", Linked: true})
		return err
	}
	if err := clone(); !errors.Is(err, ErrDomainMustBeStoppedToClone) {
		t.Errorf("while it starts: %v, want ErrDomainMustBeStoppedToClone", err)
	}
	release()
	if err := clone(); err != nil {
		t.Errorf("afterwards: %v", err)
	}
}

func TestMoveDomainStorageRefusals(t *testing.T) {
	c, dom, dir := testVM(t, "root.qcow2")
	diskPool(t, c, "other")
	move := func() error { return c.MoveDomainStorage("source", "other", nil, nil) }

	release, err := c.ShareDisks(t.Context(), "source")
	if err != nil {
		t.Fatal(err)
	}
	if err := move(); !errors.Is(err, ErrDisksBusy) {
		t.Errorf("while the disks are copied: %v, want ErrDisksBusy", err)
	}
	release()

	snap, err := dom.CreateSnapshotXML(`<domainsnapshot><name>s1</name></domainsnapshot>`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := move(); !errors.Is(err, ErrHasSnapshotsToMove) {
		t.Errorf("with snapshots: %v, want ErrHasSnapshotsToMove", err)
	}
	if err := snap.Delete(0); err != nil {
		t.Fatal(err)
	}
	snap.Free()

	if err := dom.Create(); err != nil {
		t.Fatal(err)
	}
	if err := move(); !errors.Is(err, ErrDomainMustBeStoppedToMove) {
		t.Errorf("running: %v, want ErrDomainMustBeStoppedToMove", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "root.qcow2")); err != nil {
		t.Errorf("a refused move touched the disk: %v", err)
	}
}

func TestUsesAny(t *testing.T) {
	desc := `<domain><devices>
		<disk type='file' device='disk'><source file='/new/a.qcow2'/><target dev='vda'/></disk>
		<disk type='file' device='disk'><source file='/old/b.qcow2'/><target dev='vdb'/></disk></devices></domain>`
	a := movedDisk{from: "/old/a.qcow2", to: "/new/a.qcow2", target: "vda"}
	b := movedDisk{from: "/old/b.qcow2", to: "/new/b.qcow2", target: "vdb"}
	if usesAny(desc, []movedDisk{a}) {
		t.Error("vda was repointed")
	}
	if !usesAny(desc, []movedDisk{a, b}) {
		t.Error("vdb still reads the original")
	}
}

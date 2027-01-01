package libvirt

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"libvirt.org/go/libvirt"
)

// Uses the driver of libvirt that only exists in memory.
func TestAsStoppedSnapshot(t *testing.T) {
	conn, err := libvirt.NewConnect("test:///default")
	if err != nil {
		t.Skip("no test driver:", err)
	}
	defer func() { _, _ = conn.Close() }()
	if v, err := conn.GetLibVersion(); err != nil || v < firstExternalRevert {
		t.Skip("libvirt is too old:", v, err)
	}
	dom, err := conn.DomainDefineXML(`<domain type='test'><name>snap</name><memory>65536</memory><os><type>hvm</type></os>
<devices><disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='/x/snap.qcow2'/><target dev='vda' bus='virtio'/></disk></devices></domain>`)
	if err != nil {
		t.Fatal(err)
	}
	defer dom.Free()
	domXML, err := dom.GetXMLDesc(0)
	if err != nil {
		t.Fatal(err)
	}
	above := ""
	for _, name := range []string{"root", "one", "two"} {
		s, err := dom.CreateSnapshotXML("<domainsnapshot><name>"+name+"</name><state>disk-snapshot</state>"+above+
			"<creationTime>1</creationTime><memory snapshot='no'/><disks><disk name='vda' snapshot='external'><source file='/x/snap."+name+"'/></disk></disks>"+
			domXML+"</domainsnapshot>", libvirt.DOMAIN_SNAPSHOT_CREATE_REDEFINE|libvirt.DOMAIN_SNAPSHOT_CREATE_CURRENT)
		if err != nil {
			t.Fatal(err)
		}
		s.Free()
		above = "<parent><name>" + name + "</name></parent>"
	}
	parent := func(name string) string {
		s, err := dom.SnapshotLookupByName(name, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Free()
		p, err := s.GetParent(0)
		if err != nil {
			return ""
		}
		defer p.Free()
		n, _ := p.GetName()
		return n
	}

	snap, err := dom.SnapshotLookupByName("one", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Free()
	before, _ := snap.GetXMLDesc(0)
	if !diskSnapshotState.MatchString(before) {
		t.Fatalf("this driver makes another kind of snapshot:\n%s", before)
	}
	// This driver has no images, and no flag to leave them alone.
	stopped, err := asStoppedSnapshot(dom, snap, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stopped.Free()
	after, _ := stopped.GetXMLDesc(0)
	if after != strings.Replace(before, "disk-snapshot", "shutoff", 1) {
		t.Fatalf("more than the state changed:\n%s\n---\n%s", before, after)
	}
	if one, two := parent("one"), parent("two"); one != "root" || two != "one" {
		t.Fatalf("parents: one=%q two=%q", one, two)
	}
	if cur, err := dom.SnapshotCurrent(0); err != nil {
		t.Fatal(err)
	} else if n, _ := cur.GetName(); n != "two" {
		t.Fatalf("current snapshot is %q", n)
	}
}

func TestParseSnapshotImages(t *testing.T) {
	const desc = `<domainsnapshot><name>a</name>
<disks><disk name='vda' snapshot='external'><source file='/x/d.a'/></disk><disk name='sda' snapshot='no'/></disks>
<domain type='kvm'><devices>
<disk type='file' device='disk'><source file='/x/d.qcow2'/><target dev='vda'/></disk>
<disk type='file' device='cdrom'><source file='/x/seed.iso'/><target dev='sda'/><readonly/></disk>
</devices></domain>%s</domainsnapshot>`
	for revert, want := range map[string][]string{
		"": {"/x/d.a"},
		"<revertDisks><disk name='vda' snapshot='external'><source file='/x/d.1'/></disk></revertDisks>": {"/x/d.1"},
	} {
		got, err := parseSnapshotImages(strings.Replace(desc, "%s", revert, 1))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.overlays, want) || !slices.Equal(got.base, []string{"/x/d.qcow2", "/x/seed.iso"}) {
			t.Fatalf("%q: %+v", revert, got)
		}
	}
}

func TestHoldFiles(t *testing.T) {
	dir := t.TempDir()
	stays, deleted := filepath.Join(dir, "stays"), filepath.Join(dir, "deleted")
	for _, f := range []string{stays, deleted} {
		if err := os.WriteFile(f, []byte(f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	names := func() (out []string) {
		list, _ := os.ReadDir(dir)
		for _, e := range list {
			out = append(out, e.Name())
		}
		return out
	}
	putBack, err := holdFiles([]string{stays, deleted})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(deleted); err != nil {
		t.Fatal(err)
	}
	if err := putBack(); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"deleted", "stays"}) {
		t.Fatal(got)
	}
	if b, _ := os.ReadFile(deleted); string(b) != deleted {
		t.Fatalf("other content: %q", b)
	}
	// One that cannot be held leaves nothing behind.
	if _, err := holdFiles([]string{stays, filepath.Join(dir, "missing")}); err == nil {
		t.Fatal("held a missing file")
	}
	if got := names(); !slices.Equal(got, []string{"deleted", "stays"}) {
		t.Fatal(got)
	}
}

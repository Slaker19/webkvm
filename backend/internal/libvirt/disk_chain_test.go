package libvirt

import (
	"archive/tar"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"webkvm/internal/models"
)

func snapXML(name, parent, kind, source string) string {
	if parent != "" {
		parent = "<parent><name>" + parent + "</name></parent>"
	}
	return fmt.Sprintf(`<domainsnapshot><name>%s</name><state>shutoff</state>%s<memory snapshot='no'/><disks><disk name='vda' snapshot='%s'/></disks>`+
		`<domain type='kvm'><devices><disk type='file' device='disk'><source file='%s'/><target dev='vda'/></disk></devices></domain></domainsnapshot>`, name, parent, kind, source)
}

func TestPlanSnapshots(t *testing.T) {
	chain := func(target string, paths ...string) diskChain {
		d := diskChain{target: target}
		for _, p := range paths {
			d.layers = append(d.layers, diskLayer{path: p, format: "qcow2"})
		}
		return d
	}
	inside := func(d diskChain, names ...string) diskChain {
		d.layers[0].snapshots = names
		return d
	}
	rawBase := chain("vda", "/p/vm.s1", "/p/vm.img")
	rawBase.layers[1].format = "raw"
	type def struct{ name, kind, source string }
	for _, tc := range []struct {
		name    string
		disks   []diskChain
		snaps   []def
		want    []string // name=volume[!format to merge]
		omitted []string
		flatten []string
	}{
		{name: "plain disk", disks: []diskChain{chain("vda", "/p/vm.qcow2")}},
		{name: "cloud image", disks: []diskChain{chain("vda", "/p/vm.qcow2", "/b/debian")}, want: []string{"_base=/b/debian"}},
		{name: "linked clone of a cloud VM", disks: []diskChain{chain("vda", "/p/clone", "/p/vm.qcow2", "/b/debian")},
			want: []string{"_base=/p/vm.qcow2!qcow2"}},
		{name: "snapshots", disks: []diskChain{chain("vda", "/p/vm.s2", "/p/vm.s1", "/p/vm.qcow2")},
			snaps: []def{{"s1", "external", "/p/vm.qcow2"}, {"s2", "external", "/p/vm.s1"}},
			want:  []string{"_base=/p/vm.qcow2", "s1=/p/vm.s1", "s2="}},
		{name: "snapshot of a cloud VM keeps the disk in the middle", disks: []diskChain{chain("vda", "/p/vm.s1", "/p/vm.qcow2", "/b/debian")},
			snaps: []def{{"s1", "external", "/p/vm.qcow2"}},
			want:  []string{"_base=/p/vm.qcow2!qcow2", "s1="}},
		{name: "snapshot of a raw disk", disks: []diskChain{rawBase}, snaps: []def{{"s1", "external", "/p/vm.img"}},
			want: []string{"_base=/p/vm.img!raw", "s1="}},
		{name: "reverted: the other branch is not in the chain", disks: []diskChain{chain("vda", "/p/vm.1797986131", "/p/vm.qcow2")},
			snaps: []def{{"s1", "external", "/p/vm.qcow2"}, {"s2", "external", "/p/vm.s1"}},
			want:  []string{"_base=/p/vm.qcow2", "s1="}, omitted: []string{"s2"}},
		{name: "snapshots inside the disk", disks: []diskChain{inside(chain("vda", "/p/vm.qcow2", "/b/debian"), "off")},
			snaps: []def{{"off", "internal", "/p/vm.qcow2"}, {"gone", "internal", "/p/vm.qcow2"}},
			want:  []string{"_base=/b/debian", "off="}, omitted: []string{"gone"}},
		{name: "two disks from images", disks: []diskChain{chain("vda", "/p/a", "/b/x"), chain("vdb", "/p/b", "/b/y")},
			snaps: []def{{"s1", "external", "/b/x"}}, omitted: []string{"s1"}, flatten: []string{"/p/a", "/p/b"}},
		{name: "only the second disk has layers", disks: []diskChain{chain("vda", "/p/a"), chain("vdb", "/p/b", "/b/y")}, flatten: []string{"/p/b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var snaps []snapshotDef
			for _, s := range tc.snaps {
				d, err := parseSnapshotDef(snapXML(s.name, "", s.kind, s.source))
				if err != nil {
					t.Fatal(err)
				}
				snaps = append(snaps, d)
			}
			set := planSnapshots(tc.disks, snaps)
			var got []string
			for _, s := range set.Snapshots {
				line := s.Name + "=" + s.VolumePath
				if s.Flatten != "" {
					line += "!" + s.Flatten
				}
				got = append(got, line)
			}
			if !reflect.DeepEqual(got, tc.want) || !reflect.DeepEqual(set.Omitted, tc.omitted) || !reflect.DeepEqual(set.FlattenDisks, tc.flatten) {
				t.Errorf("got %q, omitted %q, flatten %q", got, set.Omitted, set.FlattenDisks)
			}
		})
	}
}

func qemuImg(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("qemu-img", args...).CombinedOutput(); err != nil {
		t.Fatalf("qemu-img %v: %v: %s", args, err, out)
	}
}

func TestImageLayers(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
	pool := t.TempDir()
	base, active, linked := filepath.Join(pool, "base.qcow2"), filepath.Join(pool, "vm.qcow2"), filepath.Join(pool, "linked.qcow2")
	outside := filepath.Join(t.TempDir(), "outside.qcow2")
	qemuImg(t, "create", "-f", "qcow2", base, "1M")
	qemuImg(t, "create", "-f", "qcow2", "-F", "qcow2", "-b", base, active)
	qemuImg(t, "snapshot", "-c", "off", active)
	qemuImg(t, "create", "-f", "qcow2", outside, "1M")
	qemuImg(t, "create", "-f", "qcow2", "-F", "qcow2", "-b", outside, linked)
	got, err := imageLayers(active, "qcow2", []string{pool})
	if err != nil || len(got) != 2 || got[1].path != base || got[1].format != "qcow2" || !reflect.DeepEqual(got[0].snapshots, []string{"off"}) {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := imageLayers(linked, "qcow2", []string{pool}); err == nil {
		t.Error("base image outside the allowed roots accepted")
	}
	// A guest can write a qcow2 header in its raw disk, naming any file.
	if got, err := imageLayers(active, "raw", []string{pool}); err != nil || len(got) != 1 {
		t.Errorf("raw disk: %+v, %v", got, err)
	}
}

const restoredDomain = `<domain type='kvm'>
  <name>vm</name>
  <uuid>4780d70a-dd23-4a3b-9a24-c91c34fda100</uuid>
  <metadata>
    <meta xmlns="https://webvm.local/ns"><notes>x</notes></meta>
  </metadata>
  <devices>
    <disk type='file' device='disk'>
      <source file='/p/vm.qcow2'/>
      <target dev='vda' bus='virtio'/>
    </disk>
  </devices>
</domain>`

func TestSnapshotDefinition(t *testing.T) {
	domXML, err := withVMMeta(restoredDomain, models.VMMeta{OwnerID: "ana"})
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.Replace(snapXML("s2", "s1", "external", "/etc/shadow"), "<disk name='vda' snapshot='external'/>",
		"<disk name='vda' snapshot='external'><source file='/etc/passwd'/></disk>", 1)
	out, err := snapshotDefinition(raw, domXML, "/p/vm.qcow2", "/p/vm.qcow2", "/p/vm.base", true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "/etc/") {
		t.Errorf("a path of the archive survived:\n%s", out)
	}
	def, err := parseSnapshotDef(out)
	if err != nil || def.sources["vda"] != "/p/vm.base" || def.disks["vda"] != "external" {
		t.Errorf("%+v, %v\n%s", def, err, out)
	}
	if !strings.Contains(out, "file=\"/p/vm.qcow2\"") && !strings.Contains(out, "file='/p/vm.qcow2'") {
		t.Errorf("overlay missing:\n%s", out)
	}
	if extractSnapshotParent(out) != "s1" {
		t.Error("parent lost")
	}
	// A revert is refused when it would change the owner.
	if err := verifySnapshotAccessPolicy(out, models.VMMeta{OwnerID: "ana"}); err != nil {
		t.Error(err)
	}
	if out, err = snapshotDefinition(raw, domXML, "/p/vm.qcow2", "/p/vm.qcow2", "/p/vm.base", false); err != nil || extractSnapshotParent(out) != "" {
		t.Errorf("a parent that was not restored must go: %v\n%s", err, out)
	}
	if _, err := snapshotDefinition(raw, domXML, "/p/vm.qcow2", "/p/vm.qcow2", "", true); err == nil {
		t.Error("external snapshot without its image accepted")
	}
}

func TestParentsFirst(t *testing.T) {
	got := parentsFirst([]string{"c", "a", "b", "x"}, map[string]string{"c": "b", "b": "a", "x": "lost", "a": "c"})
	if want := []string{"a", "b", "c", "x"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// Before 0.1.24 the disk between the cloud image and the snapshots was left out.
func TestRestoreSaysWhenALayerIsMissing(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
	dir := t.TempDir()
	src := t.TempDir()
	image, mid, top := filepath.Join(src, "debian.qcow2"), filepath.Join(src, "vm.qcow2"), filepath.Join(src, "vm.s1")
	qemuImg(t, "create", "-f", "qcow2", image, "1M")
	qemuImg(t, "create", "-f", "qcow2", "-F", "qcow2", "-b", image, mid)
	qemuImg(t, "create", "-f", "qcow2", "-F", "qcow2", "-b", mid, top)
	for base, lacks := range map[string]bool{image: true, mid: false} {
		archive, active := filepath.Join(dir, "backup.tar"), filepath.Join(dir, "vm.qcow2")
		f, err := os.Create(archive)
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(f)
		data, err := os.ReadFile(base)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeTarEntry(tw, "snapshots/_base/"+filepath.Base(base), data, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = tw.Close()
		_ = f.Close()
		if data, err = os.ReadFile(top); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(active, data, 0o600); err != nil {
			t.Fatal(err)
		}
		var c Connector
		warnings := c.restoreSnapshots(archive, "vm", dir, active, "", nil, nil)
		if got := len(warnings) == 1 && strings.Contains(warnings[0], "vm.qcow2"); got != lacks {
			t.Errorf("%s: warnings %q", filepath.Base(base), warnings)
		}
		_ = os.Remove(filepath.Join(dir, "vm.base"))
	}
}

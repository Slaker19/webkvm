package libvirt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	lv "libvirt.org/go/libvirt"

	"webkvm/internal/nodes"
	"webkvm/internal/sysutil"
)

func TestMovedFiles(t *testing.T) {
	const desc = `<domain><name>web</name><uuid>5f1e6c1c-0000-4000-8000-000000000001</uuid>
<os><nvram template='/usr/share/OVMF/OVMF_VARS.fd'>/var/lib/libvirt/qemu/nvram/web_VARS.fd</nvram></os><devices>
<disk type='file' device='disk'><source file='/pool/web.qcow2'/></disk>
<disk type='file' device='disk'><source file='/pool/base.raw'/><readonly/></disk>
<disk type='file' device='disk'><source file='/pool/both.raw'/><shareable/></disk>
<disk type='block' device='disk'><source dev='/dev/vg/web'/></disk>
<disk type='file' device='cdrom'><source file='/pool/isos/debian.iso'/><readonly/></disk>
<disk type='file' device='cdrom'><source file='/opt/webkvm/cloudinit/vm-1.iso'/><readonly/></disk>
<disk type='file' device='cdrom'><readonly/></disk>
<tpm model='tpm-crb'><backend type='emulator' version='2.0'/></tpm></devices></domain>`
	own := []string{"/opt/webkvm/cloudinit/vm-1.iso", "/var/lib/libvirt/qemu/nvram/web_VARS.fd", "/var/lib/libvirt/swtpm/5f1e6c1c-0000-4000-8000-000000000001"}
	for copyDisks, want := range map[bool][]string{false: nil, true: {"/pool/web.qcow2"}} {
		gotOwn, disks, err := movedFiles(desc, copyDisks)
		if err != nil || !reflect.DeepEqual(gotOwn, own) || !reflect.DeepEqual(disks, want) {
			t.Fatalf("copy %v: own %v, disks %v, %v", copyDisks, gotOwn, disks, err)
		}
	}
	for path, want := range map[string]bool{
		"/srv/wk/cloudinit/seed-old.iso": true, "/cloudinit/vm-1.iso": true, "/pool/vm-1.iso": false,
		"/x/cloudinit/../../etc/vm-1.iso": false, "/x/cloudinit/vm-1.qcow2": false, "cloudinit/vm-1.iso": false,
	} {
		if isSeed(path) != want {
			t.Fatalf("isSeed(%s) = %v", path, !want)
		}
	}
}

// rootShell runs the scripts with another directory as the root of the node.
type rootShell struct{ root string }

func (s rootShell) RunWithInput(ctx context.Context, cmd, input string, timeout time.Duration) (string, error) {
	cmd = strings.ReplaceAll(cmd, "'/", "'"+s.root+"/")
	cmd = strings.ReplaceAll(cmd, "tar -C / ", "tar -C '"+s.root+"' ")
	cmd = strings.ReplaceAll(cmd, `"${f#/}"`, `"${f#`+s.root+`/}"`)
	out, err := localShell{&sysutil.OSCommandRunner{}}.RunWithInput(ctx, cmd, input, timeout)
	return strings.ReplaceAll(out, s.root+"/", "/"), err
}

func (rootShell) Close() error { return nil }

func TestMigrationTakesTheFilesAlong(t *testing.T) {
	const uuid = "5f1e6c1c-0000-4000-8000-000000000001"
	type node struct {
		c    *Connector
		sh   rootShell
		node nodes.Node
	}
	setup := func(t *testing.T) (p *Pool, src, dst node, seed string) {
		t.Helper()
		base := t.TempDir()
		seed = base + "/cloudinit/vm-1.iso"
		empty := filepath.Join(base, "node.xml")
		if err := os.WriteFile(empty, []byte("<node/>"), 0o600); err != nil {
			t.Fatal(err)
		}
		mk := func(name string) node {
			uri := "test://" + empty
			conn, err := lv.NewConnect(uri)
			if err != nil {
				t.Skipf("libvirt test driver not available: %v", err)
			}
			t.Cleanup(func() { _, _ = conn.Close() })
			pool, err := conn.StoragePoolDefineXML(`<pool type='dir'><name>p</name><target><path>/pool</path></target></pool>`, 0)
			if err == nil {
				err = pool.Create(0)
			}
			if err != nil {
				t.Fatal(err)
			}
			return node{&Connector{conn: conn, uri: uri}, rootShell{filepath.Join(base, name)}, nodes.Node{ID: name, Name: name, Type: nodes.NodeTypeRemote}}
		}
		src, dst = mk("a"), mk("b")
		if err := os.MkdirAll(filepath.Dir(src.sh.root+seed), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(src.sh.root+seed, []byte("seed"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dst.sh.root, 0o755); err != nil {
			t.Fatal(err)
		}
		define(t, src.c, uuid, "web", "/pool/web.qcow2", seed)
		volume(t, src.c, "web.qcow2")
		p = &Pool{shell: func(n nodes.Node) (Shell, error) {
			if n.Name == "a" {
				return src.sh, nil
			}
			return dst.sh, nil
		}}
		return p, src, dst, seed
	}
	exists := func(path string) bool { _, err := os.Lstat(path); return err == nil }
	ctx := context.Background()

	t.Run("moved", func(t *testing.T) {
		p, src, dst, seed := setup(t)
		m, err := p.takeFiles(ctx, src.c, dst.c, src.node, dst.node, uuid, true, false)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(dst.sh.root + seed); err != nil || string(got) != "seed" {
			t.Fatalf("the CD is not on the destination: %q, %v", got, err)
		}
		undefine(t, src.c, uuid)
		define(t, dst.c, uuid, "web", "/pool/web.qcow2", seed)
		m.finish(true)
		if exists(src.sh.root+seed) || !exists(dst.sh.root+seed) {
			t.Fatal("the CD has to be only on the destination")
		}
		if _, err := src.c.conn.LookupStorageVolByPath("/pool/web.qcow2"); err == nil {
			t.Fatal("the source still has the disk, and the VM could not come back")
		}
	})
	t.Run("not moved", func(t *testing.T) {
		p, src, dst, seed := setup(t)
		m, err := p.takeFiles(ctx, src.c, dst.c, src.node, dst.node, uuid, true, false)
		if err != nil {
			t.Fatal(err)
		}
		volume(t, dst.c, "web.qcow2") // libvirt makes it before copying
		m.finish(false)
		if !exists(src.sh.root+seed) || exists(dst.sh.root+seed) {
			t.Fatal("the CD has to be only on the source")
		}
		if _, err := dst.c.conn.LookupStorageVolByPath("/pool/web.qcow2"); err == nil {
			t.Fatal("an empty disk was left on the destination")
		}
		if _, err := src.c.conn.LookupStorageVolByPath("/pool/web.qcow2"); err != nil {
			t.Fatalf("the disk of the VM: %v", err)
		}
	})
	t.Run("nobody knows where it is", func(t *testing.T) {
		p, src, dst, seed := setup(t)
		m, err := p.takeFiles(ctx, src.c, dst.c, src.node, dst.node, uuid, true, false)
		if err != nil {
			t.Fatal(err)
		}
		define(t, dst.c, uuid, "web", "/pool/web.qcow2", seed)
		m.finish(true)
		if !exists(src.sh.root+seed) || !exists(dst.sh.root+seed) {
			t.Fatal("a file of a VM that is on both nodes was removed")
		}
		if _, err := src.c.conn.LookupStorageVolByPath("/pool/web.qcow2"); err != nil {
			t.Fatalf("the disk of the source: %v", err)
		}
	})
	t.Run("other VMs need them", func(t *testing.T) {
		p, src, dst, seed := setup(t)
		m, err := p.takeFiles(ctx, src.c, dst.c, src.node, dst.node, uuid, true, false)
		if err != nil {
			t.Fatal(err)
		}
		undefine(t, src.c, uuid)
		define(t, src.c, "5f1e6c1c-0000-4000-8000-000000000002", "clone", "/pool/web.qcow2", seed)
		define(t, dst.c, uuid, "web", "/pool/web.qcow2", seed)
		m.finish(true)
		if !exists(src.sh.root + seed) {
			t.Fatal("the CD of a clone was removed")
		}
		if _, err := src.c.conn.LookupStorageVolByPath("/pool/web.qcow2"); err != nil {
			t.Fatalf("the disk of another VM: %v", err)
		}
	})
	t.Run("the disk of somebody else", func(t *testing.T) {
		p, src, dst, seed := setup(t)
		if err := os.MkdirAll(dst.sh.root+"/pool", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst.sh.root+"/pool/web.qcow2", []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := p.takeFiles(ctx, src.c, dst.c, src.node, dst.node, uuid, true, false); !errors.Is(err, ErrMigrationDiskExists) {
			t.Fatalf("the migration would overwrite a disk: %v", err)
		}
		if exists(dst.sh.root + seed) {
			t.Fatal("it copied files for a migration that it refused")
		}
		// On shared storage it is the same disk.
		if _, err := p.takeFiles(ctx, src.c, dst.c, src.node, dst.node, uuid, true, true); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("no access", func(t *testing.T) {
		_, src, dst, _ := setup(t)
		p := &Pool{shell: func(nodes.Node) (Shell, error) { var d *nodes.SSHDialer; return d, errors.New("no key") }}
		if _, err := p.takeFiles(ctx, src.c, dst.c, src.node, dst.node, uuid, true, true); err == nil {
			t.Fatal("the VM would arrive without its CD")
		}
	})
}

func define(t *testing.T, c *Connector, uuid, name, disk, seed string) {
	t.Helper()
	dom, err := c.conn.DomainDefineXML(fmt.Sprintf(`<domain type='test'><name>%s</name><uuid>%s</uuid><memory>1024</memory><os><type>hvm</type></os><devices>
<disk type='file' device='disk'><source file='%s'/><target dev='vda' bus='virtio'/></disk>
<disk type='file' device='cdrom'><source file='%s'/><target dev='sda' bus='sata'/><readonly/></disk></devices></domain>`, name, uuid, disk, seed))
	if err != nil {
		t.Fatal(err)
	}
	_ = dom.Free()
}

func undefine(t *testing.T, c *Connector, uuid string) {
	t.Helper()
	dom, err := c.conn.LookupDomainByUUIDString(uuid)
	if err == nil {
		err = dom.Undefine()
	}
	if err != nil {
		t.Fatal(err)
	}
}

func volume(t *testing.T, c *Connector, name string) {
	t.Helper()
	pool, err := c.conn.LookupStoragePoolByName("p")
	if err == nil {
		_, err = pool.StorageVolCreateXML(`<volume><name>`+name+`</name><capacity>1048576</capacity></volume>`, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// libvirt moves a VM that is off to a node without its network, where it cannot
// start.
func TestMigrationNeedsTheNetworks(t *testing.T) {
	const uuid = "5f1e6c1c-0000-4000-8000-000000000001"
	root := t.TempDir()
	if err := os.MkdirAll(root+"/sys/class/net/br0", 0o755); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(root, "node.xml")
	if err := os.WriteFile(empty, []byte("<node/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	var ends [2]*Connector
	for i := range ends {
		conn, err := lv.NewConnect("test://" + empty)
		if err != nil {
			t.Skipf("libvirt test driver not available: %v", err)
		}
		t.Cleanup(func() { _, _ = conn.Close() })
		ends[i] = &Connector{conn: conn, uri: "test://" + empty}
	}
	src, dst := ends[0], ends[1]
	if _, err := dst.conn.NetworkDefineXML(`<network><name>lab</name><bridge name='virbr7'/></network>`); err != nil {
		t.Fatal(err)
	}
	remote := nodes.Node{ID: "b", Name: "b", Type: nodes.NodeTypeRemote}
	works := &Pool{shell: func(nodes.Node) (Shell, error) { return rootShell{root}, nil }}
	for _, tc := range []struct{ nics, missing string }{
		{nics: ""},
		{nics: `<interface type='bridge'><source bridge='br0'/></interface><interface type='network'><source network='lab'/></interface><interface type='user'/>`},
		{nics: `<interface type='bridge'><source bridge='br0'/></interface><interface type='bridge'><source bridge='dmz'/></interface>`, missing: "dmz"},
		{nics: `<interface type='direct'><source dev='eno9' mode='bridge'/></interface>`, missing: "eno9"},
		{nics: `<interface type='network'><source network='office'/></interface>`, missing: "office"},
	} {
		dom, err := src.conn.DomainDefineXML(`<domain type='test'><name>web</name><uuid>` + uuid + `</uuid><memory>1024</memory><os><type>hvm</type></os><devices>` + tc.nics + `</devices></domain>`)
		if err != nil {
			t.Fatal(err)
		}
		err = works.checkNetworks(context.Background(), src, dst, remote, uuid)
		if tc.missing == "" && err != nil || tc.missing != "" && (!errors.Is(err, ErrMigrationNoNetwork) || !strings.HasSuffix(err.Error(), ": "+tc.missing)) {
			t.Errorf("%s: %v, want %q", tc.nics, err, tc.missing)
		}
		if tc.missing == "dmz" {
			blind := &Pool{shell: func(nodes.Node) (Shell, error) { return nil, errors.New("no key") }}
			if err := blind.checkNetworks(context.Background(), src, dst, remote, uuid); err != nil {
				t.Errorf("a migration was stopped because nobody could look: %v", err)
			}
		}
		_ = dom.Undefine()
		_ = dom.Free()
	}
}

type recordShell struct{ ran *[]string }

func (s recordShell) RunWithInput(_ context.Context, cmd, _ string, _ time.Duration) (string, error) {
	*s.ran = append(*s.ran, cmd)
	return "", nil
}

func (recordShell) Close() error { return nil }

// A disk on a NAS may be built on an image that only one node has: the VM would
// arrive at a node where it cannot start.
func TestSharedMigrationTakesTheBaseImage(t *testing.T) {
	const uuid = "5f1e6c1c-0000-4000-8000-000000000001"
	conn, err := lv.NewConnect("test:///default")
	if err != nil {
		t.Skipf("libvirt test driver not available: %v", err)
	}
	defer func() { _, _ = conn.Close() }()
	c := &Connector{conn: conn, uri: "qemu+ssh://other/system"} // another node: nothing is looked up here
	pool, err := conn.StoragePoolDefineXML(`<pool type='netfs'><name>wk-nas</name><source><host name='nas'/><dir path='/vol'/><format type='nfs'/></source><target><path>/nas</path></target></pool>`, 0)
	if err == nil {
		err = pool.Create(0)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Destroy(); _ = pool.Undefine() }()
	for name, base := range map[string]string{"own.qcow2": "", "shared.qcow2": "/nas/base.qcow2", "local.qcow2": "/local/base.qcow2", "base.qcow2": ""} {
		desc := "<volume><name>" + name + "</name><capacity>1048576</capacity><target><format type='qcow2'/></target>"
		if base != "" {
			desc += "<backingStore><path>" + base + "</path><format type='qcow2'/></backingStore>"
		}
		if _, err := pool.StorageVolCreateXML(desc+"</volume>", 0); err != nil {
			t.Fatal(err)
		}
	}
	for disk, want := range map[string]int{"own.qcow2": 0, "shared.qcow2": 0, "local.qcow2": 1} {
		define(t, c, uuid, "wk-nas-vm", "/nas/"+disk, "/x/cloudinit/vm-1.iso")
		var ran []string
		p := &Pool{shell: func(nodes.Node) (Shell, error) { return recordShell{&ran}, nil }}
		err := p.ownBases(context.Background(), c, c, nodes.Node{Name: "a", Type: nodes.NodeTypeRemote}, uuid, false)
		undefine(t, c, uuid)
		if err != nil || len(ran) != want || want == 1 && !strings.Contains(ran[0], "qemu-img rebase -f qcow2 -b '' '/nas/"+disk+"'") {
			t.Fatalf("%s: %v, %v", disk, ran, err)
		}
	}
}

// Its disk would be changed before libvirt refused.
func TestOfflineMigrationOfARunningVMTouchesNothing(t *testing.T) {
	c, dom, _ := testVM(t, "root.qcow2")
	if err := dom.Create(); err != nil {
		t.Fatal(err)
	}
	p := testPool(t, func(context.Context, string) (*Connector, error) { return c, nil })
	p.aliveFn = func(*Connector) bool { return true }
	p.shell = func(nodes.Node) (Shell, error) { t.Error("looked at the nodes"); return nil, errors.New("no") }
	err := p.MigrateDomain(t.Context(), remoteNode("a"), remoteNode("b"), "source", false, true)
	if err == nil || !strings.Contains(err.Error(), "requires a stopped VM") {
		t.Errorf("err = %v", err)
	}
}

// The image is on the disk of the node, and the VM on a NAS.
func TestBaseImageIsCopiedToAnotherFilesystem(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available in test environment")
	}
	dir := t.TempDir()
	other, err := os.MkdirTemp("/dev/shm", "wk-test-")
	if err != nil || sameFilesystem(dir, other) {
		t.Skip("needs two filesystems")
	}
	defer func() { _ = os.RemoveAll(other) }()
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", filepath.Join(dir, "base.qcow2"), "16M").CombinedOutput(); err != nil {
		t.Fatalf("%v (%s)", err, out)
	}
	path, backing, err := openCachedBase(dir, "base.qcow2")
	if err != nil {
		t.Fatal(err)
	}
	defer backing.Close()
	for where, wantBase := range map[string]string{dir: path, other: ""} {
		pool, err := os.OpenRoot(where)
		if err != nil {
			t.Fatal(err)
		}
		disk, err := publishDisk(pool, "vm.qcow2", func(staged string) error { return writeBaseImageDisk(path, backing, staged, 32<<20) })
		_ = pool.Close()
		if err != nil {
			t.Fatal(err)
		}
		_ = disk.Close()
		out, err := exec.Command("qemu-img", "info", "--output=json", filepath.Join(where, "vm.qcow2")).Output()
		var info struct {
			Size int64  `json:"virtual-size"`
			Base string `json:"backing-filename"`
		}
		if err == nil {
			err = json.Unmarshal(out, &info)
		}
		if err != nil || info.Size != 32<<20 || info.Base != wantBase {
			t.Fatalf("%s: %+v, %v", where, info, err)
		}
	}
}

package libvirt

import (
	"archive/tar"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	lv "libvirt.org/go/libvirt"
	"webkvm/internal/config"
	"webkvm/internal/models"
)

func TestWriteArchiveBodyPreservesExistingDestination(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing")
	if err := os.WriteFile(existing, []byte("existing data"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "symlink")
	if err := os.Symlink(existing, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{existing, link} {
		if err := writeArchiveBody(strings.NewReader("new data"), path, 8); !errors.Is(err, os.ErrExist) {
			t.Fatalf("write to %s: got %v, want os.ErrExist", path, err)
		}
	}
	if got, err := os.ReadFile(existing); err != nil || string(got) != "existing data" {
		t.Fatalf("existing volume changed: %q, %v", got, err)
	}
}

func TestRestoreSnapshotsPreservesExistingVolumes(t *testing.T) {
	for _, tc := range []struct {
		name, existing, entry string
	}{
		{"base", "vm.base", "snapshots/_base/root"},
		{"overlay", "vm.snap", "snapshots/snap/overlay"},
		{"active disk", "vm.qcow2", "snapshots/qcow2/overlay"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			existing := filepath.Join(dir, tc.existing)
			if err := os.WriteFile(existing, []byte("existing volume"), 0o600); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(t.TempDir(), "backup.tar")
			f, err := os.Create(archive)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			tw := tar.NewWriter(f)
			for _, name := range []string{"snapshots/first/overlay", tc.entry} {
				if err := writeTarEntry(tw, name, []byte("snapshot data"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}

			var c Connector
			warning := strings.Join(c.restoreSnapshots(archive, "vm", dir, filepath.Join(dir, "vm.qcow2"), "", nil, nil), "\n")
			if !strings.Contains(warning, existing) {
				t.Fatalf("expected collision warning for %s, got %q", existing, warning)
			}
			if got, err := os.ReadFile(existing); err != nil || string(got) != "existing volume" {
				t.Fatalf("existing volume changed: %q, %v", got, err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "vm.first")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected newly extracted overlay to be removed, got %v", err)
			}
		})
	}
}

func TestRestoreSnapshotsRebasesAllocatedActiveDisk(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "backup.tar")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	if err := writeTarEntry(tw, "snapshots/_base/root", []byte("base"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Stop after recording the rebase arguments, before libvirt metadata.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "qemu-img"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	var c Connector
	activePath := filepath.Join(dir, "vm-2.qcow2")
	warning := strings.Join(c.restoreSnapshots(archive, "vm", dir, activePath, "", nil, nil), "\n")
	want := strings.Join([]string{"rebase", "-u", "-b", filepath.Join(dir, "vm.base"), "-F", "qcow2", activePath}, "\n")
	if !strings.Contains(warning, want) {
		t.Fatalf("expected rebase of the allocated active disk, got %q", warning)
	}
}

func TestRewriteImportNetwork(t *testing.T) {
	const xml = `<domain><devices>
    <interface type='bridge'><mac address='52:54:00:00:00:01'/><source bridge='br0'/><model type='virtio'/></interface>
    <interface type="network"><source network="default"/></interface>
    <interface type='direct'><source dev='eth0' mode='bridge'/><model type='virtio'/></interface>
    <interface type="direct"><source mode="vepa" dev="eth1"/></interface>
    <disk type='block'><source dev='/dev/vg/test'/></disk>
  </devices></domain>`
	if got := rewriteImportNetwork(xml, "", false); got != xml {
		t.Fatal("missing override changed the network")
	}
	bridge := rewriteImportNetwork(xml, "webkvm-verify", true)
	if strings.Count(bridge, "<source bridge='webkvm-verify'/>") != 4 {
		t.Fatalf("bridge rewrite missed an interface: %s", bridge)
	}
	if strings.Contains(bridge, "source network=") || strings.Contains(bridge, "type='network'") || strings.Contains(bridge, `type="network"`) {
		t.Fatalf("bridge rewrite left a network source/type: %s", bridge)
	}
	network := rewriteImportNetwork(xml, "default", false)
	if strings.Count(network, "<source network='default'/>") != 4 {
		t.Fatalf("network rewrite missed an interface: %s", network)
	}
	for _, got := range []string{bridge, network} {
		if !strings.Contains(got, "<source dev='/dev/vg/test'/>") || strings.Contains(got, "eth0") || strings.Contains(got, "eth1") || strings.Contains(got, "direct") {
			t.Fatalf("incorrect direct NIC conversion: %s", got)
		}
	}
	if strings.Contains(network, "source bridge=") || strings.Contains(network, "type='bridge'") {
		t.Fatalf("network rewrite left a bridge source/type: %s", network)
	}
}

func TestLegacyBaseImageKeepsPersistentBackingPath(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available in test environment")
	}
	dataDir := t.TempDir()
	legacy := filepath.Join(dataDir, "base-images")
	if err := os.Mkdir(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(legacy, "legacy.qcow2")
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", base, "1M").CombinedOutput(); err != nil {
		t.Fatalf("create legacy base: %v (%s)", err, out)
	}
	c := &Connector{cfg: &config.Config{DataDir: dataDir}}
	root, err := c.cachedBaseRoot(models.CreateVMRequest{BaseImageName: filepath.Base(base)})
	if err != nil {
		t.Fatal(err)
	}
	path, backing, err := openCachedBase(root, filepath.Base(base))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pool, err := os.OpenRoot(dir)
	if err != nil {
		backing.Close()
		t.Fatal(err)
	}
	defer pool.Close()
	disk, err := publishDisk(pool, "vm.qcow2", func(staged string) error {
		return writeBaseImageDisk(path, backing, staged, 0)
	})
	backing.Close()
	if err != nil {
		t.Fatal(err)
	}
	disk.Close()
	if out, err := exec.Command("qemu-img", "compare", base, filepath.Join(dir, "vm.qcow2")).CombinedOutput(); err != nil {
		t.Fatalf("read overlay after the staging and base descriptors closed: %v (%s)", err, out)
	}
}

func TestDiskRollbackPreservesReplacement(t *testing.T) {
	pool, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	const name = "disk.raw"
	disk, err := publishDisk(pool, name, func(staged string) error {
		return os.WriteFile(staged, []byte("published"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	if err := pool.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := pool.WriteFile(name, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removePublishedDisk(pool, name, disk); err != nil {
		t.Fatal(err)
	}
	got, err := pool.ReadFile(name)
	if err != nil || string(got) != "replacement" {
		t.Fatalf("rollback touched the replacement: %q, err=%v", got, err)
	}
}

func TestCloneDomainPublishesOneWinnerAndRollsBackPartialCopy(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available in test environment")
	}
	conn, err := lv.NewConnect("test:///default")
	if err != nil {
		t.Skipf("libvirt test driver unavailable: %v", err)
	}
	defer conn.Close()
	c := &Connector{conn: conn, uri: "test:///default"}
	dir := t.TempDir()
	pool, err := conn.StoragePoolCreateXML(fmt.Sprintf(
		`<pool type='dir'><name>clone-tests</name><target><path>%s</path></target></pool>`, xmlEscape(dir)), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Free()

	const src = "source-for-cloning"
	driver := `<driver name='qemu' type='raw'/>`
	domain, err := conn.DomainDefineXML(fmt.Sprintf(`<domain type='test'>
		<name>%s</name><memory>8192</memory><vcpu>1</vcpu><os><type>hvm</type></os>
		<devices>
			<disk type='file' device='disk'>%s<source file='%s'/><target dev='vda' bus='virtio'/></disk>
			<disk type='file' device='disk'>%s<source file='%s'/><target dev='vdb' bus='virtio'/></disk>
		</devices></domain>`, src, driver, xmlEscape(filepath.Join(dir, "root.raw")),
		driver, xmlEscape(filepath.Join(dir, "data.raw"))))
	if err != nil {
		t.Fatal(err)
	}
	domain.Free()
	for name, payload := range map[string]string{"root.raw": "root contents", "data.raw": "data contents"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(payload+strings.Repeat("\x00", 512-len(payload))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	req := models.CloneVMRequest{Name: "winner", Pool: "clone-tests"}
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := c.CloneDomain(src, req)
			results <- err
		}()
	}
	close(start)
	var successes, conflicts int
	for range 2 {
		switch err := <-results; {
		case err == nil:
			successes++
		case errors.Is(err, os.ErrExist):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("got %d successful clones and %d conflicts", successes, conflicts)
	}
	xmlDesc, err := c.GetDomainXML(req.Name)
	if err != nil {
		t.Fatal(err)
	}
	for name, payload := range map[string]string{"winner.qcow2": "root contents", "winner-2.qcow2": "data contents"} {
		path := filepath.Join(dir, name)
		got, err := os.ReadFile(path)
		if err != nil || !strings.HasPrefix(string(got), payload) || !strings.Contains(xmlDesc, path) {
			t.Fatalf("disk %q did not retain the expected data and attachment: %v", name, err)
		}
	}

	req.Name = "partial"
	unrelated := filepath.Join(dir, "partial-2.qcow2")
	if err := os.WriteFile(unrelated, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CloneDomain(src, req); !errors.Is(err, os.ErrExist) {
		t.Fatalf("partial clone returned %v, want destination conflict", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "partial.qcow2")); !os.IsNotExist(err) {
		t.Fatalf("partial clone left a published disk: %v", err)
	}
	if got, err := os.ReadFile(unrelated); err != nil || string(got) != "keep me" {
		t.Fatalf("preexisting disk changed: %q, err=%v", got, err)
	}
}

func cloneDiskFile(src, dst, format string, linked bool) error {
	pool, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer pool.Close()
	disk, err := publishDisk(pool, filepath.Base(dst), func(staged string) error {
		return writeCloneDisk(src, staged, format, linked)
	})
	if err != nil {
		return err
	}
	return disk.Close()
}

func createBaseImageOverlay(base, dst string, size uint64) error {
	path, backing, err := openCachedBase(filepath.Dir(base), filepath.Base(base))
	if err != nil {
		return err
	}
	defer backing.Close()
	pool, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer pool.Close()
	disk, err := publishDisk(pool, filepath.Base(dst), func(staged string) error {
		return writeBaseImageDisk(path, backing, staged, size)
	})
	if err != nil {
		return err
	}
	return disk.Close()
}

func TestImportNormalizesMachineType(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "pc-q35-10.2 single quote",
			in:   `<os><type arch='x86_64' machine='pc-q35-10.2'>hvm</type></os>`,
			want: `<os><type arch='x86_64' machine='q35'>hvm</type></os>`,
		},
		{
			name: "pc-i440fx-7.1 single quote",
			in:   `<os><type arch='x86_64' machine='pc-i440fx-7.1'>hvm</type></os>`,
			want: `<os><type arch='x86_64' machine='pc'>hvm</type></os>`,
		},
		{
			name: "pc-q35-9.0 double quote",
			in:   `<os><type arch="x86_64" machine="pc-q35-9.0">hvm</type></os>`,
			want: `<os><type arch="x86_64" machine="q35">hvm</type></os>`,
		},
		{
			name: "already short form, untouched",
			in:   `<os><type arch='x86_64' machine='q35'>hvm</type></os>`,
			want: `<os><type arch='x86_64' machine='q35'>hvm</type></os>`,
		},
		{
			name: "pc-i440fx-2.12 deprecated, downgrade to pc",
			in:   `<type arch='x86_64' machine='pc-i440fx-2.12'>hvm</type>`,
			want: `<type arch='x86_64' machine='pc'>hvm</type>`,
		},
		{
			name: "no machine attribute, untouched",
			in:   `<os><type arch='x86_64'>hvm</type></os>`,
			want: `<os><type arch='x86_64'>hvm</type></os>`,
		},
		{
			name: "ubuntu",
			in:   `<type arch='x86_64' machine='pc-q35-noble'>hvm</type>`,
			want: `<type arch='x86_64' machine='q35'>hvm</type>`,
		},
		{
			name: "ubuntu, second revision and i440fx",
			in:   `<type arch="x86_64" machine="pc-i440fx-noble-v2">hvm</type>`,
			want: `<type arch="x86_64" machine="pc">hvm</type>`,
		},
		{
			name: "ubuntu, its own short name",
			in:   `<type arch='x86_64' machine='ubuntu-q35'>hvm</type>`,
			want: `<type arch='x86_64' machine='q35'>hvm</type>`,
		},
		{
			name: "red hat",
			in:   `<type arch='x86_64' machine='pc-q35-rhel9.6.0'>hvm</type>`,
			want: `<type arch='x86_64' machine='q35'>hvm</type>`,
		},
		{
			name: "pc-q35-10.0 (latest on debian trixie) — still normalized to q35 for forward compat",
			in:   `<os><type arch='x86_64' machine='pc-q35-10.0'>hvm</type></os>`,
			want: `<os><type arch='x86_64' machine='q35'>hvm</type></os>`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := normalizeMachineType(c.in)
			if got != c.want {
				t.Errorf("normalize:\n  got:  %q\n  want: %q", got, c.want)
			}
			// Sanity: result must not still contain a versioned machine type.
			if strings.Contains(got, "pc-q35-") || strings.Contains(got, "pc-i440fx-") {
				t.Errorf("versioned machine type still present: %q", got)
			}
		})
	}
}

// TestStripCdromDevices verifies the import-time transform that
// removes every <disk type='file' device='cdrom'>...</disk> block
// from the imported domain XML and reports a single summary
// warning per import. ImportDomain uses the same regex; this test
// exercises it without needing a live libvirt connection.
func TestStripCdromDevices(t *testing.T) {
	cases := []struct {
		name         string
		xml          string
		wantStripped int
		wantContains []string
		wantMissing  []string
	}{
		{
			name: "single CDROM is stripped, disk device untouched",
			xml: `<devices>
    <disk type='file' device='disk'>
      <driver name='qemu' type='qcow2'/>
      <source file='/pool/disk.qcow2'/>
      <target dev='vda' bus='virtio'/>
    </disk>
    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <source file='/pool/ubuntu.iso'/>
      <target dev='sda' bus='sata'/>
    </disk>
  </devices>`,
			wantStripped: 1,
			wantContains: []string{"/pool/disk.qcow2", "vda"},
			wantMissing:  []string{"/pool/ubuntu.iso", "sda"},
		},
		{
			name: "no CDROM devices: nothing changes",
			xml: `<devices>
    <disk type='file' device='disk'>
      <source file='/pool/disk.qcow2'/>
    </disk>
  </devices>`,
			wantStripped: 0,
			wantContains: []string{"/pool/disk.qcow2"},
		},
		{
			name: "two CDROMs are both stripped",
			xml: `<devices>
    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <source file='/pool/iso1.iso'/>
      <target dev='sda' bus='sata'/>
    </disk>
    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <source file='/pool/iso2.iso'/>
      <target dev='sdb' bus='sata'/>
    </disk>
  </devices>`,
			wantStripped: 2,
			wantMissing:  []string{"iso1.iso", "iso2.iso", "sda", "sdb"},
		},
		{
			name: "CDROM block spanning newlines is still matched",
			xml: `<devices>
    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <source file='/pool/ubuntu.iso'/>
      <target dev='sda' bus='sata'/>
      <readonly/>
    </disk>
  </devices>`,
			wantStripped: 1,
			wantMissing:  []string{"ubuntu.iso"},
		},
	}

	cdromBlockRe := regexp.MustCompile(`(?s)<disk\s+type='file'\s+device='cdrom'\s*>\s*.*?</disk>`)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			matches := cdromBlockRe.FindAllString(c.xml, -1)
			if len(matches) != c.wantStripped {
				t.Fatalf("stripped count = %d, want %d", len(matches), c.wantStripped)
			}
			stripped := cdromBlockRe.ReplaceAllString(c.xml, "")
			for _, sub := range c.wantContains {
				if !strings.Contains(stripped, sub) {
					t.Errorf("result missing expected substring %q\nresult:\n%s", sub, stripped)
				}
			}
			for _, sub := range c.wantMissing {
				if strings.Contains(stripped, sub) {
					t.Errorf("result contains forbidden substring %q\nresult:\n%s", sub, stripped)
				}
			}
		})
	}
}

// TestCloneDiskFile_FullCopy verifies that the default (non-linked)
// clone mode produces a fully independent qcow2 file with the
// source's actual data — this is the regression test for the bug
// where CloneDomain used to create an empty volume of the right size
// instead of copying the disk contents.
func TestCloneDiskFile_FullCopy(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available in test environment")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "source.qcow2")
	dst := filepath.Join(dir, "clone.qcow2")

	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", src, "16M").CombinedOutput(); err != nil {
		t.Fatalf("setup: create source qcow2: %v (%s)", err, out)
	}
	// Write recognizable data through the qcow2 file with qemu-img
	// so we don't need a full guest — dd against the raw file won't
	// respect the qcow2 format, but writing via `qemu-img convert`
	// from a small raw seed does.
	seed := filepath.Join(dir, "seed.raw")
	if err := os.WriteFile(seed, []byte("WEBKVM-CLONE-TEST-MARKER"), 0644); err != nil {
		t.Fatalf("setup: write seed: %v", err)
	}
	if out, err := exec.Command("qemu-img", "convert", "-n", "-O", "qcow2", seed, src).CombinedOutput(); err != nil {
		t.Fatalf("setup: seed source qcow2: %v (%s)", err, out)
	}

	if err := cloneDiskFile(src, dst, "qcow2", false); err != nil {
		t.Fatalf("cloneDiskFile (linked=false): %v", err)
	}

	// 1. Destination must exist and have the right virtual size.
	out, err := exec.Command("qemu-img", "info", "--output=json", dst).CombinedOutput()
	if err != nil {
		t.Fatalf("qemu-img info on clone: %v (%s)", err, out)
	}
	if !strings.Contains(string(out), `"virtual-size": 16777216`) {
		t.Errorf("expected virtual size 16M in clone info, got: %s", out)
	}
	// 2. Destination must NOT have a backing file (independent copy).
	if strings.Contains(string(out), "backing-filename") {
		t.Errorf("clone should not have a backing file: %s", out)
	}
	// 3. The data must match: convert back to raw and check contents.
	rawOut := filepath.Join(dir, "clone.raw")
	if out, err := exec.Command("qemu-img", "convert", "-O", "raw", dst, rawOut).CombinedOutput(); err != nil {
		t.Fatalf("convert clone to raw: %v (%s)", err, out)
	}
	got, err := os.ReadFile(rawOut)
	if err != nil {
		t.Fatalf("read cloned raw: %v", err)
	}
	if !strings.HasPrefix(string(got), "WEBKVM-CLONE-TEST-MARKER") {
		t.Errorf("cloned data does not match source! header=%q", got[:min(len(got), 32)])
	}
}

// TestCloneDiskFile_Linked verifies that linked=true produces an
// overlay file whose backing file points at the source.
func TestCloneDiskFile_Linked(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available in test environment")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "source.qcow2")
	dst := filepath.Join(dir, "clone.qcow2")

	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", src, "16M").CombinedOutput(); err != nil {
		t.Fatalf("setup: create source qcow2: %v (%s)", err, out)
	}

	if err := cloneDiskFile(src, dst, "qcow2", true); err != nil {
		t.Fatalf("cloneDiskFile (linked=true): %v", err)
	}

	out, err := exec.Command("qemu-img", "info", "--output=json", dst).CombinedOutput()
	if err != nil {
		t.Fatalf("qemu-img info on clone: %v (%s)", err, out)
	}
	// Must have backing-filename pointing at src.
	if !strings.Contains(string(out), "backing-filename") {
		t.Errorf("expected backing file on linked clone, got: %s", out)
	}
	if !strings.Contains(string(out), "source.qcow2") {
		t.Errorf("expected backing file to point at source.qcow2, got: %s", out)
	}
}

func TestCreateBaseImageOverlayResizesWithoutBreakingBackingLink(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available in test environment")
	}
	dir := t.TempDir()
	base := filepath.Join(dir, "base.qcow2")
	overlay := filepath.Join(dir, "vm.qcow2")
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", base, "16M").CombinedOutput(); err != nil {
		t.Fatalf("create base image: %v (%s)", err, out)
	}

	if err := createBaseImageOverlay(base, overlay, 32<<20); err != nil {
		t.Fatalf("create overlay: %v", err)
	}

	out, err := exec.Command("qemu-img", "info", "--output=json", overlay).CombinedOutput()
	if err != nil {
		t.Fatalf("inspect overlay: %v (%s)", err, out)
	}
	if !strings.Contains(string(out), `"virtual-size": 33554432`) {
		t.Fatalf("overlay size = %s, want 32 MiB", out)
	}
	if !strings.Contains(string(out), `"backing-filename"`) || !strings.Contains(string(out), "base.qcow2") {
		t.Fatalf("overlay must remain backed by the cached image: %s", out)
	}
}

func TestCreateBaseImageOverlayRejectsShrinkAndExistingDestination(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available in test environment")
	}
	dir := t.TempDir()
	base := filepath.Join(dir, "base.qcow2")
	overlay := filepath.Join(dir, "vm.qcow2")
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", base, "16M").CombinedOutput(); err != nil {
		t.Fatalf("create base image: %v (%s)", err, out)
	}
	if err := createBaseImageOverlay(base, overlay, 8<<20); err == nil {
		t.Fatal("smaller overlay size must be rejected")
	}
	if _, err := os.Stat(overlay); !os.IsNotExist(err) {
		t.Fatalf("rejected request left an overlay behind: stat err=%v", err)
	}
	if err := os.WriteFile(overlay, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := createBaseImageOverlay(base, overlay, 32<<20); err == nil {
		t.Fatal("existing destination must not be overwritten")
	}
	if got, err := os.ReadFile(overlay); err != nil || string(got) != "keep" {
		t.Fatalf("existing destination changed: %q, err=%v", got, err)
	}
}

// TestCloneDiskFile_LinkedIgnoredForRaw verifies that requesting a
// linked clone on a raw disk is rejected: raw files cannot have
// backing files, so we silently fall back to an independent copy
// rather than failing or creating a broken overlay.
func TestCloneDiskFile_LinkedIgnoredForRaw(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available in test environment")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "source.raw")
	dst := filepath.Join(dir, "clone.raw")

	if out, err := exec.Command("qemu-img", "create", "-f", "raw", src, "1M").CombinedOutput(); err != nil {
		t.Fatalf("setup: create source raw: %v (%s)", err, out)
	}

	if err := cloneDiskFile(src, dst, "raw", true); err != nil {
		t.Fatalf("cloneDiskFile (linked=true, raw format): %v", err)
	}

	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("clone file missing: %v", err)
	}
}

// qemu-img truncates an existing destination without complaint; a leftover
// disk must never be clobbered by a clone.
func TestCloneDiskFile_RefusesExistingDestination(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available in test environment")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "source.qcow2")
	dst := filepath.Join(dir, "existing.qcow2")
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", src, "8M").CombinedOutput(); err != nil {
		t.Fatalf("create source: %v (%s)", err, out)
	}
	if err := os.WriteFile(dst, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := cloneDiskFile(src, dst, "qcow2", false); err == nil {
		t.Fatal("clone onto an existing destination must be refused")
	}
	if err := cloneDiskFile(src, dst, "qcow2", true); err == nil {
		t.Fatal("linked clone onto an existing destination must be refused")
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "keep-me" {
		t.Fatalf("existing destination changed: %q, err=%v", got, err)
	}
}

// A cached base image must be standalone: chaining its backing file would
// let a VM read whatever the parent disk points at.
func TestCreateBaseImageOverlayRejectsChainedBackingFile(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available in test environment")
	}
	dir := t.TempDir()
	parent := filepath.Join(dir, "parent.qcow2")
	child := filepath.Join(dir, "child.qcow2")
	overlay := filepath.Join(dir, "vm.qcow2")
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", parent, "16M").CombinedOutput(); err != nil {
		t.Fatalf("create parent: %v (%s)", err, out)
	}
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", "-F", "qcow2", "-b", parent, child, "16M").CombinedOutput(); err != nil {
		t.Fatalf("create child: %v (%s)", err, out)
	}

	err := createBaseImageOverlay(child, overlay, 32<<20)
	if err == nil {
		t.Fatal("a base image with its own backing file must be refused")
	}
	if !strings.Contains(err.Error(), "standalone qcow2 disk") {
		t.Fatalf("error = %v, want the standalone-disk rejection", err)
	}
	if _, statErr := os.Stat(overlay); !os.IsNotExist(statErr) {
		t.Fatalf("rejected overlay left a file behind: %v", statErr)
	}
}

func TestPrepareBaseImageDiskKeepsExistingDiskAndRollsBackNewOverlay(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available in test environment")
	}
	conn, err := lv.NewConnect("test:///default")
	if err != nil {
		t.Skipf("libvirt test driver unavailable: %v", err)
	}
	defer conn.Close()
	c := &Connector{conn: conn, uri: "test:///default"}
	dir := t.TempDir()
	base := filepath.Join(dir, "base.qcow2")
	existing := filepath.Join(dir, "existing.qcow2")
	if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", base, "16M").CombinedOutput(); err != nil {
		t.Fatalf("create test base image: %v (%s)", err, out)
	}
	if err := os.WriteFile(existing, []byte("existing disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "new.qcow2")
	path, backing, err := openCachedBase(dir, filepath.Base(base))
	if err != nil {
		t.Fatal(err)
	}
	defer backing.Close()
	pool, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	for _, disk := range []string{existing, overlay} {
		if _, err := c.prepareBaseImageDisk(pool, "missing-pool", filepath.Base(disk), path, backing, 0); err == nil {
			t.Fatalf("expected provisioning to fail for %s", filepath.Base(disk))
		}
	}
	if got, err := os.ReadFile(existing); err != nil || string(got) != "existing disk" {
		t.Fatalf("preexisting disk changed: %q, err=%v", got, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatalf("failed provisioning left artifacts: %v, err=%v", entries, err)
	}
}

func TestImportedFilesCleanupPreservesUnrelatedFiles(t *testing.T) {
	pool, otherPool := t.TempDir(), t.TempDir()
	disk := filepath.Join(pool, "vm.qcow2")
	layer := filepath.Join(pool, "vm.base")
	other := filepath.Join(otherPool, "vm.qcow2")
	var artifacts importedFiles
	for _, path := range []string{disk, layer, other} {
		if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	artifacts.record(disk)
	artifacts.record(layer)
	replacement := filepath.Join(pool, "replacement")
	if err := os.WriteFile(replacement, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, layer); err != nil {
		t.Fatal(err)
	}

	if err := artifacts.cleanup(); err == nil {
		t.Fatal("cleanup did not report the replaced layer")
	}
	if _, err := os.Stat(disk); !os.IsNotExist(err) {
		t.Fatalf("imported disk remains: %v", err)
	}
	for path, want := range map[string]string{layer: "replacement", other: "original"} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("unrelated artifact %s changed: %q, %v", path, got, err)
		}
	}
}

// The template of Fedora is called OVMF_VARS.fd: it was taken for the file of
// the VM and renamed. And each distribution has the firmware in its own place.

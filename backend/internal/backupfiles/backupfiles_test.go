package backupfiles

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"

	"webkvm/internal/sysutil"
)

type member struct {
	name, body, link string
	kind             byte
}

func archive(t *testing.T, name string, members []member) OpenFunc {
	t.Helper()
	var buf bytes.Buffer
	var w io.WriteCloser = gzip.NewWriter(&buf)
	if strings.HasSuffix(name, ".zst") {
		w, _ = zstd.NewWriter(&buf)
	}
	tw := tar.NewWriter(w)
	for _, m := range members {
		kind := m.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Typeflag: kind, Linkname: m.link, Size: int64(len(m.body)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, m.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), w.Close()); err != nil {
		t.Fatal(err)
	}
	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(buf.Bytes())), nil }
}

func names(list []Entry) string {
	var out []string
	for _, e := range list {
		out = append(out, fmt.Sprintf("%s:%s:%d", e.Name, e.Type, e.Size))
	}
	return strings.Join(out, " ")
}

func tarNames(t *testing.T, file string) map[string]string {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]string{}
	for tr := tar.NewReader(f); ; {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[hdr.Name] = string(b) + hdr.Linkname
	}
}

func TestContainerTree(t *testing.T) {
	root := rootfsPrefix
	open := archive(t, "x.tar.gz", []member{
		{name: "backup/", kind: tar.TypeDir},
		{name: "backup/index.yaml", body: "x"},
		{name: root + "/", kind: tar.TypeDir},
		{name: root + "/etc/", kind: tar.TypeDir},
		{name: root + "/etc/hosts", body: "127.0.0.1"},
		{name: root + "/etc/mtab", kind: tar.TypeSymlink, link: "/proc/mounts"},
		{name: root + "/usr/", kind: tar.TypeDir},
		{name: root + "/usr/tool", body: "binary"},
		{name: root + "/opt/", kind: tar.TypeDir},
		{name: root + "/opt/a", kind: tar.TypeLink, link: root + "/usr/tool"},
		{name: root + "/opt/b", kind: tar.TypeLink, link: root + "/usr/tool"},
		{name: "backup/container/rootfs-evil/x", body: "no"},
	})
	ctx := context.Background()
	dir := t.TempDir()
	tree, err := Open(ctx, open, "x.tar.gz", dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	for p, want := range map[string]string{
		"":              "etc:dir:0 opt:dir:0 usr:dir:0",
		"/etc/":         "hosts:file:9 mtab:link:0",
		"opt/../../opt": "a:file:6 b:file:6",
	} {
		list, _, err := tree.List(ctx, p)
		if err != nil || names(list) != want {
			t.Errorf("List(%q) = %q, %v; want %q", p, names(list), err, want)
		}
	}
	for _, p := range []string{"/nope", "/etc/hosts", "/../backup", "a\x00b"} {
		if _, _, err := tree.List(ctx, p); !errors.Is(err, ErrNotFound) {
			t.Errorf("List(%q): %v", p, err)
		}
	}
	for p, want := range map[string]string{"/etc/hosts": "127.0.0.1", "/opt/b": "binary"} {
		dest := filepath.Join(dir, strings.ReplaceAll(p, "/", "_"))
		isDir, err := tree.Fetch(ctx, p, dest)
		b, _ := os.ReadFile(dest)
		if err != nil || isDir || string(b) != want {
			t.Errorf("Fetch(%q) = %q, dir %v, %v", p, b, isDir, err)
		}
	}
	if _, err := tree.Fetch(ctx, "/etc/mtab", filepath.Join(dir, "link")); !errors.Is(err, ErrNotFound) {
		t.Errorf("a symbolic link was fetched: %v", err)
	}
	// Hard links to a file outside the folder carry its contents.
	isDir, err := tree.Fetch(ctx, "/opt", filepath.Join(dir, "opt.tar"))
	if err != nil || !isDir {
		t.Fatalf("Fetch dir: %v %v", isDir, err)
	}
	got := tarNames(t, filepath.Join(dir, "opt.tar"))
	if len(got) != 2 || got["a"] != "binary" || got["b"] != "a" {
		t.Fatalf("folder tar = %v", got)
	}
}

func TestOpenRejectsOtherArchives(t *testing.T) {
	for name, m := range map[string][]member{
		"config.tar.zst": {{name: "groups.json", body: "{}"}},
		"optimised":      {{name: "backup/index.yaml", body: "x"}, {name: "backup/container.bin", body: "x"}},
	} {
		if _, err := Open(context.Background(), archive(t, "a.tar.zst", m), "a.tar.zst", t.TempDir(), nil); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

const testDomain = `<domain><devices>
<disk device="cdrom"><driver type="raw"/><source file="/iso/x.iso"/></disk>
<disk device="disk"><driver type="qcow2"/><source file="/pool/vm.snap1"/></disk>
<disk device="disk"><driver type="raw"/><source file="/pool/data.raw"/></disk>
</devices></domain>`

func withGuestfish(t *testing.T) {
	t.Helper()
	prev := LookGuestfish
	LookGuestfish = func() error { return nil }
	t.Cleanup(func() { LookGuestfish = prev })
}

// fakeGuestfish answers like guestfish 1.54 does, errors included.
type fakeGuestfish struct {
	calls   []string
	answers map[string]string
	errPath string
	backing map[string]string // staged content -> qemu-img info answer
}

func (f *fakeGuestfish) run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, line)
	switch {
	case name == "sh":
		f.errPath = args[2]
		return []byte("GUESTFISH_PID=77; export GUESTFISH_PID\n"), nil
	case name == "qemu-img" && args[0] == "info":
		b, _ := os.ReadFile(args[len(args)-1])
		return []byte(f.backing[string(b)]), nil
	case name == "guestfish":
		key := strings.TrimPrefix(strings.Join(args[2:], " "), "-")
		if out, ok := f.answers[key]; ok {
			if strings.HasPrefix(out, "libguestfs: error:") {
				old, _ := os.ReadFile(f.errPath)
				return nil, os.WriteFile(f.errPath, append(old, out+"\n"...), 0o600)
			}
			return []byte(out), nil
		}
	}
	return nil, nil
}

func (f *fakeGuestfish) called(part string) bool {
	return slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, part) })
}

func TestDiskTree(t *testing.T) {
	withGuestfish(t)
	open := archive(t, "vm.tar.zst", []member{
		{name: "domain.xml", body: testDomain},
		{name: "snapshots/_base/base.qcow2", body: "BASE"},
		{name: "disks/vm.snap1", body: "TOP"},
		{name: "disks/data.raw", body: "RAW"},
	})
	f := &fakeGuestfish{
		backing: map[string]string{
			"TOP":  `{"backing-filename":"/var/lib/live/base.qcow2","backing-filename-format":"qcow2"}`,
			"BASE": `{}`,
		},
		answers: map[string]string{
			"inspect-os":                        "/dev/sda1\n",
			"inspect-get-mountpoints /dev/sda1": "/boot: /dev/sda2\n/: /dev/sda1\n",
			"is-dir /":                          "true\n",
			"is-dir /gone":                      "false\n",
			"readdir /":                         "[0] = {\n  ino: 2\n  ftyp: d\n  name: .\n}\n[1] = {\n  ino: 3\n  ftyp: r\n  name: b: c\n}\n[2] = {\n  ino: 4\n  ftyp: r\n  name: a\nb\n}\n[3] = {\n  ino: 5\n  ftyp: r\n  name: it's\n}\n",
			"lstatnslist / 'a\nb' 'b: c'":       "[0] = {\n  st_ino: 4\n  st_size: 7\n  st_mtime_sec: 9\n}\n[1] = {\n  st_ino: -1\n  st_size: 0\n  st_mtime_sec: 0\n}\n",
			"is-file /big":                      "true\n",
			"filesize /big":                     "1\n",
		},
	}
	dir := t.TempDir()
	dest := filepath.Join(dir, "big")
	f.answers["download /big "+dest] = "libguestfs: error: download: /big: Input/output error"
	ctx := context.Background()
	tree, err := Open(ctx, open, "vm.tar.zst", dir, &sysutil.MockCommandRunner{Handler: f.run})
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(f.calls, "\n"))
	}
	images := filepath.Join(dir, "images")
	for _, want := range []string{
		// The live path in the header is replaced by the staged copy.
		"qemu-img rebase -u -f qcow2 -F qcow2 -b " + images + "/0.img " + images + "/1.img",
		"--format=qcow2 -a " + images + "/1.img --format=raw -a " + images + "/2.img",
		"guestfish --listen --ro",
	} {
		if !f.called(want) {
			t.Errorf("missing call %q in\n%s", want, strings.Join(f.calls, "\n"))
		}
	}
	rootAt := slices.IndexFunc(f.calls, func(c string) bool { return strings.HasSuffix(c, "-mount-ro /dev/sda1 /") })
	bootAt := slices.IndexFunc(f.calls, func(c string) bool { return strings.HasSuffix(c, "-mount-ro /dev/sda2 /boot") })
	if rootAt < 0 || bootAt < rootAt {
		t.Errorf("mount order: / at %d, /boot at %d", rootAt, bootAt)
	}
	list, _, err := tree.List(ctx, "/")
	if err != nil || names(list) != "a\nb:file:7 b: c:file:-1 it's:file:-1" {
		t.Errorf("List = %q, %v", names(list), err)
	}
	if _, _, err := tree.List(ctx, "/gone"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing directory: %v", err)
	}
	if _, err := tree.Fetch(ctx, "/big", dest); err == nil || !strings.Contains(err.Error(), "Input/output error") {
		t.Errorf("a failed download must be reported: %v", err)
	}
	tree.Close()
	if !f.called("--remote=77 -- exit") {
		t.Error("guestfish was left running")
	}
	if _, _, err := tree.List(ctx, "/"); err == nil {
		t.Error("a closed tree still answers")
	}
}

// A disk the guest does not mount by itself must not disappear.
func TestDiskTreeShowsOtherDisks(t *testing.T) {
	withGuestfish(t)
	xml := `<domain><devices><disk device="disk"><driver type="raw"/><source file="/p/d.raw"/></disk></devices></domain>`
	open := archive(t, "vm.tar.gz", []member{{name: "domain.xml", body: xml}, {name: "disks/d.raw", body: "RAW"}})
	mounts := func(answers map[string]string) string {
		t.Helper()
		f := &fakeGuestfish{answers: answers}
		tree, err := Open(context.Background(), open, "vm.tar.gz", t.TempDir(), &sysutil.MockCommandRunner{Handler: f.run})
		if err != nil {
			t.Fatal(err)
		}
		tree.Close()
		var got []string
		for _, c := range f.calls {
			if _, m, ok := strings.Cut(c, "-mount-ro "); ok {
				got = append(got, m)
			}
		}
		return strings.Join(got, ", ")
	}
	if got := mounts(map[string]string{
		"inspect-os":                             "/dev/rhel/root\n",
		"inspect-get-mountpoints /dev/rhel/root": "/home: /dev/rhel/home\n/: /dev/rhel/root\n",
		"list-filesystems":                       "/dev/sdb1: ntfs\n/dev/rhel/home: xfs\n/dev/rhel/root: xfs\n/dev/sda3: swap\n",
	}); got != "/dev/rhel/root /system, /dev/rhel/home /system/home, /dev/sdb1 /sdb1" {
		t.Errorf("with a data disk: %s", got)
	}
	if got := mounts(map[string]string{
		"inspect-os": "btrfsvol:/dev/sda2/root\n",
		"inspect-get-mountpoints btrfsvol:/dev/sda2/root": "/: btrfsvol:/dev/sda2/root\n/boot: /dev/sda1\n",
		"list-filesystems": "/dev/sda1: ext4\n/dev/sda2: btrfs\nbtrfsvol:/dev/sda2/home: btrfs\nbtrfsvol:/dev/sda2/root: btrfs\n",
	}); got != "btrfsvol:/dev/sda2/root /, /dev/sda1 /boot" {
		t.Errorf("btrfs subvolumes are not other disks: %s", got)
	}
}

func TestDiskTreeWithoutSystem(t *testing.T) {
	withGuestfish(t)
	xml := `<domain><devices><disk device="disk"><driver type="raw"/><source file="/p/d.raw"/></disk></devices></domain>`
	open := archive(t, "vm.tar.gz", []member{{name: "domain.xml", body: xml}, {name: "disks/d.raw", body: "RAW"}})
	f := &fakeGuestfish{answers: map[string]string{
		"inspect-os":       "",
		"list-filesystems": "/dev/sda1: ext4\n/dev/sda2: swap\n/dev/vg/data: xfs\n/dev/sda3: crypto_LUKS\n",
	}}
	tree, err := Open(context.Background(), open, "vm.tar.gz", t.TempDir(), &sysutil.MockCommandRunner{Handler: f.run})
	if err != nil {
		t.Fatal(err)
	}
	tree.Close()
	if !f.called("-mount-ro /dev/sda1 /sda1") || !f.called("-mount-ro /dev/vg/data /vg-data") || f.called("sda2 /") || f.called("sda3 /") {
		t.Fatalf("calls:\n%s", strings.Join(f.calls, "\n"))
	}
	f = &fakeGuestfish{answers: map[string]string{"list-filesystems": "/dev/sda3: crypto_LUKS\n"}}
	if _, err := Open(context.Background(), open, "vm.tar.gz", t.TempDir(), &sysutil.MockCommandRunner{Handler: f.run}); !errors.Is(err, ErrNoFilesystem) {
		t.Fatalf("encrypted disk: %v", err)
	}
	if !f.called("-- exit") {
		t.Error("guestfish was left running after the failure")
	}
}

func TestMissingBaseImageIsRefused(t *testing.T) {
	withGuestfish(t)
	open := archive(t, "vm.tar.gz", []member{{name: "domain.xml", body: testDomain}, {name: "disks/vm.snap1", body: "TOP"}})
	f := &fakeGuestfish{backing: map[string]string{"TOP": `{"backing-filename":"/etc/shadow","backing-filename-format":"raw"}`}}
	_, err := Open(context.Background(), open, "vm.tar.gz", t.TempDir(), &sysutil.MockCommandRunner{Handler: f.run})
	if err == nil || !strings.Contains(err.Error(), "shadow is not in the backup") || f.called("sh -c") {
		t.Fatalf("err = %v, calls = %v", err, f.calls)
	}
}

func TestNoGuestfish(t *testing.T) {
	prev := LookGuestfish
	LookGuestfish = func() error { return ErrNoGuestfs }
	defer func() { LookGuestfish = prev }()
	open := archive(t, "vm.tar.gz", []member{{name: "domain.xml", body: testDomain}, {name: "disks/vm.snap1", body: "TOP"}})
	if _, err := Open(context.Background(), open, "vm.tar.gz", t.TempDir(), nil); !errors.Is(err, ErrNoGuestfs) {
		t.Fatalf("err = %v", err)
	}
}

func TestCopySparse(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "d")
	body := append(make([]byte, 3<<20), "end"...)
	if err := copySparse(context.Background(), dest, bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, body) {
		t.Fatal("contents differ")
	}
}

// TestRealGuestfish runs against the real tools; set WEBKVM_TEST_GUESTFISH=1
// on a disposable machine.
func TestRealGuestfish(t *testing.T) {
	if os.Getenv("WEBKVM_TEST_GUESTFISH") == "" {
		t.Skip("WEBKVM_TEST_GUESTFISH not set")
	}
	src := t.TempDir()
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Env = append(os.Environ(), "LIBGUESTFS_BACKEND=direct")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	base, top := filepath.Join(src, "base.qcow2"), filepath.Join(src, "top.qcow2")
	run("guestfish", "disk-create", base, "qcow2", "300M", ":", "add", base, ":", "run", ":",
		"part-disk", "/dev/sda", "gpt", ":", "mkfs", "ext4", "/dev/sda1", ":", "mount", "/dev/sda1", "/", ":",
		"mkdir-p", "/home/ana", ":", "write", "/home/ana/nota ñ.txt", "hola")
	run("qemu-img", "create", "-f", "qcow2", "-b", base, "-F", "qcow2", top)
	run("guestfish", "--format=qcow2", "-a", top, "-m", "/dev/sda1", "write", "/home/ana/nueva", "encima")
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	xml := `<domain><devices><disk device="disk"><driver type="qcow2"/><source file="/live/top.qcow2"/></disk></devices></domain>`
	open := archive(t, "vm.tar.gz", []member{
		{name: "domain.xml", body: xml},
		{name: "snapshots/_base/base.qcow2", body: read(base)},
		{name: "disks/top.qcow2", body: read(top)},
	})
	_ = os.Remove(base)
	_ = os.Remove(top)
	dir := t.TempDir()
	ctx := context.Background()
	tree, err := Open(ctx, open, "vm.tar.gz", dir, sysutil.DefaultRunner)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	list, _, err := tree.List(ctx, "/sda1/home/ana")
	if err != nil || names(list) != "nota ñ.txt:file:4 nueva:file:6" {
		t.Fatalf("List = %q, %v", names(list), err)
	}
	out := filepath.Join(dir, "f")
	if _, err := tree.Fetch(ctx, "/sda1/home/ana/nota ñ.txt", out); err != nil || read(out) != "hola" {
		t.Fatalf("Fetch = %q, %v", read(out), err)
	}
	if isDir, err := tree.Fetch(ctx, "/sda1/home", out+".tar"); err != nil || !isDir {
		t.Fatalf("Fetch dir: %v", err)
	}
	if got := tarNames(t, out+".tar"); got["./ana/nueva"] != "encima" {
		t.Fatalf("tar = %v", got)
	}
	if _, err := tree.Fetch(ctx, "/sda1/nope", out+"2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file: %v", err)
	}
}

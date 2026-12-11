package pve

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestConfigKeyFromDevname(t *testing.T) {
	cases := map[string]string{
		"drive-scsi0":            "scsi0",
		"drive-virtio3":          "virtio3",
		"drive-sata1":            "sata1",
		"drive-efidisk0":         "efidisk0",
		"drive-tpmstate0-backup": "tpmstate0",
		"drive-scsi0.raw":        "scsi0",
	}
	for in, want := range cases {
		if got := configKeyFromDevname(in); got != want {
			t.Errorf("configKeyFromDevname(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseConfFileMatchesQmConfigFormat(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "qemu-server.conf")
	body := "agent: enabled=1\nbios: ovmf\ncores: 2\n\n# a comment\nname: box\nsata0: nvme0:1/vm-1-disk-1.raw,size=8G\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := parseConfFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg["bios"] != "ovmf" || cfg["cores"] != "2" || cfg["name"] != "box" {
		t.Fatalf("bad parse: %+v", cfg)
	}
	if _, ok := cfg["# a comment"]; ok {
		t.Error("comment kept as a key")
	}
	c, err := ParseConfig(1, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Disks) != 1 || c.Disks[0].SizeGB != 8 {
		t.Fatalf("disk not parsed from the extracted config: %+v", c.Disks)
	}
}

func TestShellQuoteNeutralisesInjection(t *testing.T) {
	cases := []string{
		"/var/tmp/webkvm-pve-abc123",
		"/tmp/x'; rm -rf / #",
		"$(id)",
		"`id`",
		"a\nb",
	}
	for _, in := range cases {
		q := shellQuote(in)
		if !strings.HasPrefix(q, "'") || !strings.HasSuffix(q, "'") {
			t.Errorf("shellQuote(%q) = %q: not single-quoted", in, q)
		}
		// A single quote inside must be closed, escaped and reopened.
		if strings.Count(q, "'") < 2 {
			t.Errorf("shellQuote(%q) = %q: quotes unbalanced", in, q)
		}
		if strings.Contains(q, `'\''`) == false && strings.Contains(in, "'") {
			t.Errorf("shellQuote(%q) = %q: inner quote not escaped", in, q)
		}
	}
}

func TestWriteArchiveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	disk1 := filepath.Join(dir, "a.qcow2")
	disk2 := filepath.Join(dir, "b.qcow2")
	if err := os.WriteFile(disk1, []byte("disk-one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(disk2, []byte("disk-two"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "vm.tar.zst")
	xml := "<domain type='kvm'><name>vm</name></domain>\n"
	if err := writeArchive(context.Background(), out, xml,
		[]localDisk{{Path: disk1, Key: "scsi0"}, {Path: disk2, Key: "scsi1"}}); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	got := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := io.Copy(&buf, tr); err != nil {
			t.Fatal(err)
		}
		got[hdr.Name] = buf.String()
	}
	if got["domain.xml"] != xml {
		t.Errorf("domain.xml = %q", got["domain.xml"])
	}
	if got["disks/a.qcow2"] != "disk-one" || got["disks/b.qcow2"] != "disk-two" {
		t.Errorf("disks not archived under disks/: %v", keys(got))
	}
	if !strings.Contains(got["manifest.txt"], "disk0=a.qcow2") {
		t.Errorf("manifest = %q", got["manifest.txt"])
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestDevnameAndQmdumpMap(t *testing.T) {
	cases := map[string]string{
		"disk-drive-scsi0.raw":    "drive-scsi0",
		"disk-drive-efidisk0.raw": "drive-efidisk0",
		"drive-scsi1":             "drive-scsi1",
	}
	for in, want := range cases {
		if got := devnameFromFile(in); got != want {
			t.Errorf("devnameFromFile(%q) = %q, want %q", in, got, want)
		}
	}
	if got := configKeyFromDevname("drive-scsi0"); got != "scsi0" {
		t.Errorf("configKeyFromDevname(drive-scsi0) = %q", got)
	}

	dir := t.TempDir()
	p := filepath.Join(dir, "qemu-server.conf")
	body := "scsi0: nvme0:1/vm-1-disk-0.raw,size=1G\n#qmdump#map:scsi0:drive-scsi0:nvme0:raw:\n#qmdump#map:efidisk0:drive-efidisk0:nvme0:raw:\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	m := parseQmdumpMap(p)
	if m["drive-scsi0"] != "scsi0" || m["drive-efidisk0"] != "efidisk0" {
		t.Fatalf("bad map: %+v", m)
	}
}

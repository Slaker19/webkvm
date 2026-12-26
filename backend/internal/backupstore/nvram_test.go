package backupstore

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"

	"webkvm/internal/models"
)

func TestNVRAMPath(t *testing.T) {
	for in, want := range map[string]string{
		`<os><loader type='pflash'>/c.fd</loader></os>`:                                             "",
		`<os><nvram template='/t.fd'/><boot dev='hd'/></os>`:                                        "",
		`<nvram template='/t.fd'/><x><nvram>/a</nvram></x>`:                                         "/a",
		`<nvram>/n/a_VARS.fd</nvram>`:                                                               "/n/a_VARS.fd",
		`<nvram template='/t.fd' templateFormat='raw' format='raw'>/n/a&amp;b_VARS.fd</nvram>`:      "/n/a&b_VARS.fd",
		"<nvram type='file' template='/t.fd'>\n  <source file='/n/b_VARS.fd' index='1'/>\n</nvram>": "/n/b_VARS.fd",
		`<nvram type='network'><source protocol='iscsi' name='x/0'/></nvram>`:                       "",
	} {
		if got := NVRAMPath(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestReadNVRAM(t *testing.T) {
	dir := t.TempDir()
	vars, link := filepath.Join(dir, "VARS.fd"), filepath.Join(dir, "link")
	if err := os.WriteFile(vars, []byte("vars"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(vars, link); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, MaxNVRAMBytes+1); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, want string
		bad        bool
	}{{vars, "vars", false}, {filepath.Join(dir, "none"), "", false}, {link, "", true}, {dir, "", true}, {big, "", true}} {
		got, err := ReadNVRAM("<nvram>" + tc.path + "</nvram>")
		if string(got) != tc.want || (err != nil) != tc.bad {
			t.Errorf("%s: %q, %v", tc.path, got, err)
		}
	}
}

func TestArchiveHasTheUEFIVariables(t *testing.T) {
	dir := t.TempDir()
	disk, vars := filepath.Join(dir, "a.raw"), filepath.Join(dir, "a_VARS.fd")
	for path, content := range map[string]string{disk: "disk", vars: "variables"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	members := func(nvram string) map[string]string {
		t.Helper()
		var out bytes.Buffer
		vm := VMBackup{ID: "a", DomainXML: "<domain><os><nvram>" + nvram + "</nvram></os></domain>", Disks: []models.DiskInfo{{Device: "disk", Source: disk}}}
		if _, err := ProduceVMArchive(t.Context(), vm, ProducerOpts{Compression: "gzip"}, &out); err != nil {
			t.Fatal(err)
		}
		zr, err := gzip.NewReader(&out)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]string{}
		for tr := tar.NewReader(zr); ; {
			hdr, err := tr.Next()
			if err == io.EOF {
				return found
			}
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			found[hdr.Name] = string(body)
		}
	}
	if got := members(vars); got[NVRAMEntry] != "variables" || got["disks/a.raw"] != "disk" {
		t.Errorf("members %v", got)
	}
	// A VM that never started has none, and the backup is good without them.
	if got := members(vars + ".none"); len(got) != 3 {
		t.Errorf("members %v", got)
	}
}

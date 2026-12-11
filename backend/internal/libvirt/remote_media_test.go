package libvirt

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webkvm/internal/config"
	"webkvm/internal/models"
)

func TestValidRemoteVolumePath(t *testing.T) {
	for _, p := range []string{"/srv/isos/debian.iso", "/var/lib/libvirt/images/a b.img"} {
		if !validRemoteVolumePath(p) {
			t.Errorf("%q rejected", p)
		}
	}
	for _, p := range []string{"", "debian.iso", "srv/x.iso", "/srv/../etc/passwd", "/srv//x.iso", "/srv/x.iso/",
		"/srv/x'.iso", "/srv/x\n.iso", "/srv/x<y>.iso", "/srv/a\\b.iso", "/srv/x\".iso"} {
		if validRemoteVolumePath(p) {
			t.Errorf("%q accepted", p)
		}
	}
}

// A remote connector never resolves media against THIS host's filesystem:
// even a file that exists locally is refused unless the node's libvirt
// reports it as one of its volumes.
func TestResolveCreateMediaRemoteNeverUsesLocalFS(t *testing.T) {
	c := NewTestConnector("qemu+ssh://user@node2.example/system")
	for _, m := range []string{"/etc/hostname", "debian.iso", "../x.iso"} {
		if _, err := c.resolveCreateMedia(m, models.MediaScope{Admin: true}); err == nil {
			t.Fatalf("%q resolved without the node", m)
		}
	}
	if _, err := c.resolveCreateMedia("/srv/isos/debian.iso", models.MediaScope{Admin: true}); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("unconnected node: %v", err)
	}
}

func TestMediaHelpersExported(t *testing.T) {
	if !ValidPoolName("east-isos") || ValidPoolName("../x") || ValidPoolName("..") {
		t.Fatal("ValidPoolName")
	}
	if !IsMediaVolumeName("a.ISO") || !IsMediaVolumeName("b.img") || IsMediaVolumeName("c.qcow2") {
		t.Fatal("IsMediaVolumeName")
	}
}

func TestResolveLocalCreateMedia(t *testing.T) {
	cfg := &config.Config{DataDir: t.TempDir()}
	c := NewConnector(testConnURI, cfg)
	if err := c.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	diskDir, isoDir := cfg.DiskPoolPath(), cfg.ISOPoolPath()
	for name, dir := range map[string]string{config.DiskPoolName: diskDir, config.ISOPoolName: isoDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		pool, err := c.Get().StoragePoolDefineXML(fmt.Sprintf("<pool type='dir'><name>%s</name><target><path>%s</path></target></pool>", name, xmlEscape(dir)), 0)
		if err != nil {
			t.Fatal(err)
		}
		pool.Free()
	}
	disk := filepath.Join(diskDir, "disk.iso")
	rawDisk := filepath.Join(diskDir, "disk.img")
	iso := filepath.Join(isoDir, "installer.iso")
	rawMedia := filepath.Join(isoDir, "installer.IMG")
	for _, path := range []string{disk, rawDisk, iso, rawMedia} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(disk, filepath.Join(isoDir, "alias.iso")); err != nil {
		t.Fatal(err)
	}
	operator := models.MediaScope{AllowedPools: map[string]bool{config.DiskPoolName: true, config.ISOPoolName: true}}
	for _, tc := range []struct {
		name, ref, want string
	}{
		{"shared basename", "installer.iso", iso},
		{"shared absolute", iso, iso},
		{"raw media in ISO pool", rawMedia, ""},
		{"private raw image", rawDisk, ""},
		{"private image with ISO suffix", "disk.iso", ""},
		{"symlink into disk pool", "alias.iso", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := c.resolveCreateMedia(tc.ref, operator)
			if tc.want == "" {
				if got != "" || !errors.Is(err, ErrCreateMediaForbidden) {
					t.Fatalf("expected media denial, got %q, %v", got, err)
				}
			} else if got != tc.want || err != nil {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	blocked := models.MediaScope{AllowedPools: map[string]bool{config.DiskPoolName: true}}
	if got, err := c.resolveCreateMedia(iso, blocked); got != "" || err == nil {
		t.Fatalf("pool ACL was ignored: %q, %v", got, err)
	}
	if got, err := c.resolveCreateMedia(rawDisk, models.MediaScope{Admin: true}); got != rawDisk || err != nil {
		t.Fatalf("administrator behavior changed: %q, %v", got, err)
	}
}

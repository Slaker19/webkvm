package libvirt

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestDiskSourceXML(t *testing.T) {
	for _, c := range []struct{ path, kind, source string }{
		{"/opt/pool/a&b.qcow2", "file", "<source file='/opt/pool/a&amp;b.qcow2'/>"},
		{"/dev/disk/by-path/ip-nas-lun-1", "block", "<source dev='/dev/disk/by-path/ip-nas-lun-1'/>"},
	} {
		if kind, source := diskSourceXML(c.path); kind != c.kind || source != c.source {
			t.Errorf("diskSourceXML(%q) = %s, %s; want %s, %s", c.path, kind, source, c.kind, c.source)
		}
	}
}

func TestLunServer(t *testing.T) {
	for _, c := range []struct {
		path, host, port string
		ok               bool
	}{
		{"/dev/disk/by-path/ip-192.0.2.5:3260-iscsi-iqn.2026-12.lab:one-lun-1", "192.0.2.5", "3260", true},
		{"/dev/disk/by-path/ip-2001:db8::5:3261-iscsi-iqn.2026-12.lab:one-lun-1", "2001:db8::5", "3261", true},
		{"/dev/disk/by-path/pci-0000:00:1f.2-ata-1", "", "", false},
		{"/dev/zvol/tank/vm", "", "", false},
	} {
		if host, port, ok := lunServer(c.path); host != c.host || port != c.port || ok != c.ok {
			t.Errorf("lunServer(%q) = %q, %q, %v", c.path, host, port, ok)
		}
	}
}

// A VM with an iSCSI disk cannot start while the server is off, and one whose
// server refuses connections does answer.
func TestDisksOfAnISCSIServer(t *testing.T) {
	files, _, err := (&Connector{}).domainFiles(`<domain><devices><disk type='block' device='disk'>
		<driver name='qemu' type='raw'/><source dev='/dev/disk/by-path/ip-127.0.0.1:1-iscsi-iqn.a:one-lun-1'/></disk></devices></domain>`, false)
	if err != nil || len(files) != 1 {
		t.Fatalf("domainFiles = %q, %v", files, err)
	}
	defer func(dial func(context.Context, string, string) (net.Conn, error)) { dialServer = dial }(dialServer)
	var failure error
	dialServer = func(_ context.Context, _, address string) (net.Conn, error) {
		if address != "127.0.0.1:1" {
			t.Errorf("connected to %s", address)
		}
		return nil, failure
	}
	failure = syscall.ECONNREFUSED
	if err := filesAnswer(files...); err != nil {
		t.Errorf("a server that refuses connections: %v", err)
	}
	failure = os.ErrDeadlineExceeded
	if err := filesAnswer(files...); !errors.Is(err, ErrPoolDown) {
		t.Errorf("a server that is off: %v, want ErrPoolDown", err)
	}
}

func TestLunWorks(t *testing.T) {
	dir := t.TempDir()
	defer func(old string) { sysBlock = old }(sysBlock)
	sysBlock = filepath.Join(dir, "sys")
	lun := filepath.Join(dir, "ip-nas-lun-1")
	if lunWorks(lun) {
		t.Error("a disk that is not there works")
	}
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "sdc"), nil, 0o600), os.Symlink("sdc", lun),
		os.MkdirAll(filepath.Join(sysBlock, "sdc/device"), 0o700)); err != nil {
		t.Fatal(err)
	}
	for state, want := range map[string]bool{"running\n": true, "transport-offline\n": false, "blocked\n": false} {
		if err := os.WriteFile(filepath.Join(sysBlock, "sdc/device/state"), []byte(state), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := lunWorks(lun); got != want {
			t.Errorf("state %q: works = %v, want %v", state, got, want)
		}
	}
}

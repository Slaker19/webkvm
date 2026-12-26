package libvirt

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUptimeComesFromTheProcessStart(t *testing.T) {
	old := qemuRunDir
	qemuRunDir = t.TempDir()
	t.Cleanup(func() { qemuRunDir = old })
	write := func(name string, started time.Time) {
		p := filepath.Join(qemuRunDir, name+".pid")
		if err := os.WriteFile(p, []byte("42"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, started, started); err != nil {
			t.Fatal(err)
		}
	}
	write("web", time.Now().Add(-time.Hour))
	write("future", time.Now().Add(time.Hour))

	local := &Connector{uri: "qemu:///system"}
	if got := local.uptimeSec("web"); got < 3600 || got > 3610 {
		t.Errorf("uptime = %d, want about 3600", got)
	}
	for _, name := range []string{"stopped", "future", "../web", ""} {
		if got := local.uptimeSec(name); got != 0 {
			t.Errorf("%q: uptime = %d, want 0", name, got)
		}
	}
	remote := &Connector{uri: "qemu+ssh://root@node/system"}
	if got := remote.uptimeSec("web"); got != 0 {
		t.Errorf("remote uptime = %d, want 0 (this host's file says nothing about it)", got)
	}
}

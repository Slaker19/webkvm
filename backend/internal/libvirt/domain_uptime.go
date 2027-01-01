package libvirt

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// qemuRunDir is where the local libvirtd leaves "<name>.pid" when it starts a
// QEMU process. The file is not rewritten when libvirtd restarts.
var qemuRunDir = "/run/libvirt/qemu"

// uptimeSec returns how long ago the VM's process was started on this host, or
// 0 when that is not known. libvirt has no call for it, so VMs on a remote
// connection report 0: a made-up figure (the CPU time, for instance) would
// read as a VM that has just been restarted.
func (c *Connector) uptimeSec(name string) int64 {
	if !strings.HasPrefix(c.uri, "qemu:///") || name != filepath.Base(name) {
		return 0
	}
	st, err := os.Stat(filepath.Join(qemuRunDir, name+".pid"))
	if err != nil {
		return 0
	}
	up := time.Since(st.ModTime())
	if up < 0 {
		return 0
	}
	return max(1, int64(up.Seconds())) // 0 means unknown
}

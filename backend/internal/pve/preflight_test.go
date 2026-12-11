package pve

import (
	"strings"
	"testing"
)

func TestToolsCheckNeedsDifferentToolsPerGuestType(t *testing.T) {
	remote := RemoteCheck{VMA: false, QEMUImg: true, Zstd: true}
	if c := toolsCheck(remote, TypeQEMU); c.OK || !strings.Contains(c.Detail, "vma") {
		t.Errorf("a VM without vma must fail: %+v", c)
	}
	// The container path only runs vzdump, which needs zstd.
	if c := toolsCheck(remote, TypeLXC); !c.OK {
		t.Errorf("a container does not need vma: %+v", c)
	}
	if c := toolsCheck(RemoteCheck{}, TypeLXC); c.OK || !strings.Contains(c.Detail, "zstd") {
		t.Errorf("a container without zstd must fail: %+v", c)
	}
}

func TestGuestDetailNamesTheMismatch(t *testing.T) {
	ct := &Guest{VMID: 101, Name: "alpine", Type: TypeLXC, DisksGB: 2}
	c := Check{Detail: guestDetail(101, TypeQEMU, ct)}
	if strings.Contains(c.Detail, "contenedor") == false {
		t.Errorf("a container asked as a VM should say so: %q", c.Detail)
	}
	if missing := guestDetail(999, TypeQEMU, nil); !strings.Contains(missing, "999") {
		t.Errorf("a missing guest should name it: %q", missing)
	}
}

func TestRequiredWorkBytesAlwaysLeavesRoomForTheQcow2(t *testing.T) {
	if got := requiredWorkBytes(0); got != 1<<30 {
		t.Errorf("with no disk information, ask for 1 GB, got %d", got)
	}
	if got := requiredWorkBytes(10); got != 11<<30 {
		t.Errorf("10 GB of raw disks plus one qcow2, got %d", got)
	}
}

func TestSubnetHostsSkipsNetworkAndBroadcast(t *testing.T) {
	hosts := subnetHosts([]byte{192, 168, 1, 37})
	if len(hosts) != 254 {
		t.Fatalf("a /24 has 254 usable hosts, got %d", len(hosts))
	}
	if hosts[0] != "192.168.1.1" || hosts[253] != "192.168.1.254" {
		t.Errorf("unexpected range %s..%s", hosts[0], hosts[253])
	}
}

func TestSkipDiscoveryInterfaceLeavesPhysicalBridges(t *testing.T) {
	for _, name := range []string{"docker0", "veth1234", "incusbr0", "virbr0", "br-abcd"} {
		if !skipDiscoveryInterface(name) {
			t.Errorf("%s should be skipped", name)
		}
	}
	for _, name := range []string{"br0", "eth0", "enp1s0", "bond0"} {
		if skipDiscoveryInterface(name) {
			t.Errorf("%s is a LAN interface and must be scanned", name)
		}
	}
}

// The login page is the only anonymous endpoint on current PVE releases.
func TestLooksLikeProxmoxRecognisesTheLoginPage(t *testing.T) {
	real := []byte(`<html><head><title>Proxmox Virtual Environment</title>
<script>Proxmox = { Setup: { auth_cookie_name: 'PVEAuthCookie' }, NodeName: 'pve', NodeArch: 'amd64' };</script>
<link href="/pve2/theme/css/proxmox-dark.css" /></head></html>`)
	if !looksLikeProxmox(real) {
		t.Fatal("the PVE login page must be recognised")
	}
	if got := nodeNameFromPage(real); got != "pve" {
		t.Errorf("node name: got %q", got)
	}
	for _, other := range []struct {
		name string
		body []byte
	}{
		{"nginx", []byte("<html><title>Welcome to nginx</title></html>")},
		{"empty", nil},
		{"partial", []byte("<script>pve2</script>")},
	} {
		if looksLikeProxmox(other.body) {
			t.Errorf("%s must not be taken for a Proxmox node", other.name)
		}
	}
}

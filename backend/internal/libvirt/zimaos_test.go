package libvirt

import "testing"

func TestZimaOSProfile(t *testing.T) {
	t.Setenv("WEBKVM_ZIMAOS", "1")
	const code = "/usr/share/qemu/edk2-x86_64-code.fd"
	const vars = "/usr/share/qemu/edk2-i386-vars.fd"
	exists := func(p string) bool { return p == code || p == vars }
	c, _, v, _ := resolveOVMFFiles(exists)
	if c != code || v != vars || !IsManagedBridge("virbr0") || validBridgeName("virbr0") {
		t.Fatal("expected ZimaOS firmware and protected NAT bridge")
	}
	t.Setenv("WEBKVM_ZIMAOS", "")
	if c, _, _, _ := resolveOVMFFiles(exists); c == code {
		t.Fatal("ZimaOS profile must be opt-in")
	}
}

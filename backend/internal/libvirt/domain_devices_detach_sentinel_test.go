package libvirt

import (
	"errors"
	"testing"

	libvirt "libvirt.org/go/libvirt"
)

func TestLiveDetachNotReleasedReturnsSentinelAndKeepsConfig(t *testing.T) {
	withShortTimeout(t)
	f := &fakeDomain{present: true, releases: false}

	err := detachDomainDevice(f, "<dev/>", libvirt.DOMAIN_DEVICE_MODIFY_LIVE|libvirt.DOMAIN_DEVICE_MODIFY_CONFIG, devPresent)

	if !errors.Is(err, ErrDeviceStillAttached) {
		t.Fatalf("err = %v, want errors.Is(ErrDeviceStillAttached)", err)
	}
	if f.configCalls != 0 {
		t.Fatalf("persistent config changed although the live device was not released (config calls: %d)", f.configCalls)
	}
}

func TestConfigOnlyDetachLeavesLiveAndXMLUntouched(t *testing.T) {
	f := &fakeDomain{present: true}

	if err := detachDomainDevice(f, "<dev/>", libvirt.DOMAIN_DEVICE_MODIFY_CONFIG, nil); err != nil {
		t.Fatalf("config-only detach failed: %v", err)
	}
	if f.liveCalls != 0 || f.xmlCalls != 0 || f.configCalls != 1 {
		t.Fatalf("unexpected calls: live=%d xml=%d config=%d", f.liveCalls, f.xmlCalls, f.configCalls)
	}
}

func TestFindDiskBlockByTargetInInactiveXML(t *testing.T) {
	inactive := `<domain type='kvm'><devices>
  <disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='/a.qcow2'/><target dev='vda' bus='virtio'/></disk>
  <disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='/b.qcow2'/><target dev='vdb' bus='virtio'/></disk>
</devices></domain>`

	block, err := findDiskBlockByTarget(inactive, "vdb")
	if err != nil {
		t.Fatalf("findDiskBlockByTarget(vdb) failed: %v", err)
	}
	if !diskTargetPresent(block, "vdb") || diskTargetPresent(block, "vda") {
		t.Fatalf("unexpected disk block: %s", block)
	}
	if _, err := findDiskBlockByTarget(inactive, "vdz"); err == nil {
		t.Fatal("expected error for missing disk target")
	}
}

func TestDetachRunningCDROMReturnsSentinel(t *testing.T) {
	refused := libvirt.Error{Code: libvirt.ERR_OPERATION_UNSUPPORTED, Message: "disk device type 'cdrom' cannot be detached"}
	if err := detachDiskErr(refused, "<disk type='file' device='cdrom'>"); !errors.Is(err, ErrCDROMNeedsShutdown) {
		t.Fatalf("cdrom: err = %v", err)
	}
	if err := detachDiskErr(refused, "<disk type='file' device='disk'>"); errors.Is(err, ErrCDROMNeedsShutdown) {
		t.Fatal("a plain disk must keep the libvirt error")
	}
	if err := detachDiskErr(nil, "device='cdrom'"); err != nil {
		t.Fatalf("nil error became %v", err)
	}
}

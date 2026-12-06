package libvirt

import (
	"errors"
	"testing"
	"time"

	libvirt "libvirt.org/go/libvirt"
)

// fakeDomain stands in for *libvirt.Domain. Its live XML contains the device
// while present is true. A LIVE detach returns liveErr if set; otherwise it
// returns nil and, if releases is true, removes the device from the live XML.
// A CONFIG detach always succeeds and is recorded in configCalls.
type fakeDomain struct {
	present     bool
	releases    bool
	liveErr     error
	liveCalls   int
	configCalls int
	xmlCalls    int
}

func (f *fakeDomain) DetachDeviceFlags(_ string, flags libvirt.DomainDeviceModifyFlags) error {
	if flags&libvirt.DOMAIN_DEVICE_MODIFY_LIVE != 0 {
		f.liveCalls++
		if f.liveErr != nil {
			return f.liveErr
		}
		if f.releases {
			f.present = false
		}
		return nil
	}
	f.configCalls++
	return nil
}

func (f *fakeDomain) GetXMLDesc(_ libvirt.DomainXMLFlags) (string, error) {
	f.xmlCalls++
	if f.present {
		return "<dev/>", nil
	}
	return "", nil
}

func devPresent(x string) bool { return x == "<dev/>" }

func withShortTimeout(t *testing.T) {
	t.Helper()
	old := liveDetachTimeout
	liveDetachTimeout = 20 * time.Millisecond
	t.Cleanup(func() { liveDetachTimeout = old })
}

// Libvirt accepted the live detach, but the device stays in the live XML.
// The error must be returned and the persistent config must not be touched.
func TestLiveDetachNotReleasedKeepsConfig(t *testing.T) {
	withShortTimeout(t)
	f := &fakeDomain{present: true, releases: false}

	err := detachDomainDevice(f, "<dev/>", libvirt.DOMAIN_DEVICE_MODIFY_LIVE|libvirt.DOMAIN_DEVICE_MODIFY_CONFIG, devPresent)

	if err == nil {
		t.Fatal("device still attached to the running domain was reported as detached")
	}
	if f.configCalls != 0 {
		t.Fatalf("persistent config changed although the live device was not released (config calls: %d)", f.configCalls)
	}
}

// The device leaves the live XML: then the config detach runs, in that order.
func TestLiveDetachReleasedThenConfig(t *testing.T) {
	withShortTimeout(t)
	f := &fakeDomain{present: true, releases: true}

	if err := detachDomainDevice(f, "<dev/>", libvirt.DOMAIN_DEVICE_MODIFY_LIVE|libvirt.DOMAIN_DEVICE_MODIFY_CONFIG, devPresent); err != nil {
		t.Fatalf("released device reported as failure: %v", err)
	}
	if f.liveCalls != 1 || f.configCalls != 1 {
		t.Fatalf("expected one live and one config call, got live=%d config=%d", f.liveCalls, f.configCalls)
	}
}

// A live error from libvirt is returned as is; the config is not touched.
func TestLiveDetachErrorReturned(t *testing.T) {
	withShortTimeout(t)
	f := &fakeDomain{present: true, liveErr: errors.New("device busy")}

	if err := detachDomainDevice(f, "<dev/>", libvirt.DOMAIN_DEVICE_MODIFY_LIVE|libvirt.DOMAIN_DEVICE_MODIFY_CONFIG, devPresent); err == nil {
		t.Fatal("live error was swallowed")
	}
	if f.configCalls != 0 {
		t.Fatalf("config changed after a live error (config calls: %d)", f.configCalls)
	}
}

// Stopped domain: config-only detach, no live request and no live verification.
func TestConfigOnlyDetachSkipsVerification(t *testing.T) {
	f := &fakeDomain{present: true}

	if err := detachDomainDevice(f, "<dev/>", libvirt.DOMAIN_DEVICE_MODIFY_CONFIG, devPresent); err != nil {
		t.Fatalf("config-only detach failed: %v", err)
	}
	if f.liveCalls != 0 || f.xmlCalls != 0 || f.configCalls != 1 {
		t.Fatalf("unexpected calls: live=%d xml=%d config=%d", f.liveCalls, f.xmlCalls, f.configCalls)
	}
}

// USB presence check: IDs match with or without 0x and in any case.
func TestUSBHostdevAttachedMatchesLiveXMLOnly(t *testing.T) {
	live := "<domain><devices>" + usbHostdevXML("0x046d", "0xc52b") + "</devices></domain>"

	if !usbHostdevAttached(live, "0x046d", "0xc52b") {
		t.Fatal("attached device not found in live XML")
	}
	if !usbHostdevAttached(live, "0X046D", "0XC52B") {
		t.Fatal("ID match must ignore case")
	}
	if !usbHostdevAttached(live, "046D", "C52B") {
		t.Fatal("IDs without 0x prefix must match")
	}
	if usbHostdevAttached("<domain><devices></devices></domain>", "0x046d", "0xc52b") {
		t.Fatal("device absent from live XML reported as attached")
	}
}

func TestDiskTargetPresent(t *testing.T) {
	x := `<disk type='file'><target dev='vdb' bus='virtio'/></disk>`
	if !diskTargetPresent(x, "vdb") {
		t.Fatal("vdb not found")
	}
	if diskTargetPresent(x, "vd") || diskTargetPresent(x, "vdc") {
		t.Fatal("partial or other target matched")
	}
}

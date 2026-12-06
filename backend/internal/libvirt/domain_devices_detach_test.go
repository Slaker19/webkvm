package libvirt

import (
	"errors"
	"testing"

	libvirt "libvirt.org/go/libvirt"
)

// fakeDeviceDetacher records every detach request. Live requests fail with
// liveErr; config-only requests succeed.
type fakeDeviceDetacher struct {
	liveErr error
	calls   []libvirt.DomainDeviceModifyFlags
}

func (f *fakeDeviceDetacher) DetachDeviceFlags(_ string, flags libvirt.DomainDeviceModifyFlags) error {
	f.calls = append(f.calls, flags)
	if flags&libvirt.DOMAIN_DEVICE_MODIFY_LIVE != 0 {
		return f.liveErr
	}
	return nil
}

// A failed live detach of a running device must be reported. Before the fix,
// DetachDisk and DetachNetworkIface retried with CONFIG only, which succeeded: the persistent config
// lost the disk, the running domain kept it attached, and the API reported
// success.
func TestDetachDeviceLiveFailureIsReturnedNotRetried(t *testing.T) {
	live := libvirt.DOMAIN_DEVICE_MODIFY_LIVE | libvirt.DOMAIN_DEVICE_MODIFY_CONFIG
	f := &fakeDeviceDetacher{liveErr: errors.New("device busy")}

	err := detachDomainDevice(f, "<disk/>", live)

	if err == nil {
		t.Fatal("live detach failure was reported as success")
	}
	if len(f.calls) != 1 {
		t.Fatalf("expected exactly one detach request, got %d: %v", len(f.calls), f.calls)
	}
	if f.calls[0]&libvirt.DOMAIN_DEVICE_MODIFY_LIVE == 0 {
		t.Fatalf("first request must be the live one, got flags %v", f.calls[0])
	}
}

// Config-only detach (stopped domain) still succeeds.
func TestDetachDeviceConfigOnlySucceeds(t *testing.T) {
	f := &fakeDeviceDetacher{liveErr: errors.New("must not be called")}

	if err := detachDomainDevice(f, "<disk/>", libvirt.DOMAIN_DEVICE_MODIFY_CONFIG); err != nil {
		t.Fatalf("config-only detach failed: %v", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("expected one request, got %d", len(f.calls))
	}
}

// A USB device defined only in the persistent config must not get LIVE, or the
// live detach fails and the device stays out of the persistent config.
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

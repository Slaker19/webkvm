package libvirt

import (
	"testing"
	"time"

	libvirt "libvirt.org/go/libvirt"
)

func TestLibvirtLeasesFromList(t *testing.T) {
	exp := time.Unix(1800000000, 0)
	raw := []libvirt.NetworkDHCPLease{
		{IPaddr: "192.168.122.50", Mac: "52:54:00:AA:BB:CC", Hostname: "*", Clientid: "01:52:54", ExpiryTime: exp},
		{IPaddr: "", Mac: "52:54:00:00:00:00"},
		{IPaddr: "fd8d::5", Mac: "52:54:00:00:00:02", Hostname: "v6guest", ExpiryTime: exp},
	}
	out := libvirtLeasesFromList(raw)
	if len(out) != 2 || out[0].Hostname != "" || out[0].MAC != "52:54:00:aa:bb:cc" || !out[0].Expiry.Equal(exp) || out[1].Hostname != "v6guest" {
		t.Fatalf("libvirtLeasesFromList = %+v", out)
	}
}

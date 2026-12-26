package libvirt

import (
	"errors"
	"strings"
	"testing"
	"time"

	lv "libvirt.org/go/libvirt"

	"webkvm/internal/netfile"
)

// A VM that starts with the host cannot if the pool of its disk is not there
// yet, whether the pool takes seconds or hours.
func TestVMsStartWhenTheirPoolDoes(t *testing.T) {
	for _, tc := range []struct {
		stopped bool
		uptime  time.Duration
		want    bool
	}{
		{false, time.Minute, true}, {true, time.Minute, false}, {false, time.Hour, false},
	} {
		stopped := tc.stopped
		c, dom, dir := testVM(t, "root.qcow2")
		if err := dom.SetAutostart(true); err != nil {
			t.Fatal(err)
		}
		if stopped { // by somebody, so it stays off
			if err := dom.Create(); err != nil {
				t.Fatal(err)
			}
			if err := dom.Destroy(); err != nil {
				t.Fatal(err)
			}
		}
		// The one of testVM has no configuration to start from.
		pool, err := c.storage().LookupStoragePoolByName("vms")
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Free()
		if err := pool.Destroy(); err != nil {
			t.Fatal(err)
		}
		pool, err = c.storage().StoragePoolDefineXML("<pool type='dir'><name>vms</name><target><path>"+xmlEscape(dir)+"</path></target></pool>", 0)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Free()
		if err := pool.SetAutostart(true); err != nil {
			t.Fatal(err)
		}
		c.poolsChanged()
		if err := c.waitForPools(t.Context(), 5*time.Second, tc.uptime); err != nil {
			t.Fatal(err)
		}
		state, _, err := dom.GetState()
		if err != nil {
			t.Fatal(err)
		}
		if running := state == lv.DOMAIN_RUNNING; running != tc.want {
			t.Errorf("case %+v: running after its pool started: %v", tc, running)
		}
	}
}

// Stopping a VM whose disks are on a server that is off blocks libvirt, and with
// it every other VM.
func TestVMsAreNotStoppedWithTheirServerOff(t *testing.T) {
	c, dom, dir := testVM(t, "root.qcow2")
	if err := dom.Create(); err != nil {
		t.Fatal(err)
	}
	real := statPath
	defer func() { statPath = real }()
	statPath = func(path string, wait time.Duration) (netfile.Info, error) {
		if strings.HasPrefix(path, dir) {
			return netfile.Info{}, netfile.ErrNoAnswer
		}
		return real(path, wait)
	}
	for name, stop := range map[string]func(string) error{"shut down": c.ShutdownDomain, "force off": c.ForceOffDomain, "delete": c.DeleteDomain} {
		if err := stop("source"); !errors.Is(err, ErrStopNeedsStorage) || !errors.Is(err, ErrPoolDown) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := c.SuspendDomain("source"); !errors.Is(err, ErrPoolDown) {
		t.Errorf("suspend: %v", err)
	}
	if on, err := dom.IsActive(); err != nil || !on {
		t.Fatalf("still on = %v, %v", on, err)
	}

	statPath = real
	if err := c.ForceOffDomain("source"); err != nil {
		t.Errorf("with the server back: %v", err)
	}
	if on, err := dom.IsActive(); err != nil || on {
		t.Errorf("on = %v, %v", on, err)
	}
}

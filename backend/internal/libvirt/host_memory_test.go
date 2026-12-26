package libvirt

import "testing"

func TestHostMemoryMB(t *testing.T) {
	c := NewConnector("test:///default", nil)
	if err := c.ensureConnected(); err != nil {
		t.Skipf("libvirt test driver not available: %v", err)
	}
	defer c.Close()
	// The test driver always describes a host with 3 GiB.
	if got := c.HostMemoryMB(); got != 3072 {
		t.Fatalf("HostMemoryMB = %d", got)
	}
}

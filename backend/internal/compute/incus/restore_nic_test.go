package incus

import (
	"testing"
	"webkvm/internal/compute"
)

func TestRestoreNICDisabled(t *testing.T) {
	for _, network := range []string{"", "br0"} {
		dev, changed := restoreNIC(map[string]string{"type": "none"}, compute.ImportOpts{Network: network})
		if changed || len(dev) != 1 || dev["type"] != "none" {
			t.Fatalf("disabled device changed: %v", dev)
		}
	}
	dev, changed := restoreNIC(map[string]string{"type": "nic", "network": "old"}, compute.ImportOpts{Network: "br0"})
	if !changed || dev["network"] != "" || dev["parent"] != "br0" || dev["hwaddr"] == "" {
		t.Fatalf("invalid bridge: %v", dev)
	}
}

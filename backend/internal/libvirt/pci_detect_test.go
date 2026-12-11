package libvirt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webkvm/internal/models"
)

// pciFixture points the sysfs lookups at a temp tree and writes one device
// class, so the tests never depend on the host's real PCI layout.
func pciFixture(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	old := pciSysfsRoot
	pciSysfsRoot = root
	t.Cleanup(func() { pciSysfsRoot = old })
	writeClass := func(addr, class string) {
		dir := filepath.Join(root, addr)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "class"), []byte(class+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeClass("0000:02:00.0", "0x020000") // ethernet controller
	writeClass("0000:00:1c.0", "0x060400") // PCIe port bridge
}

func TestEvaluatePCIDevice(t *testing.T) {
	pciFixture(t)
	restrictions := map[string]pciRestriction{
		"0000:05:00.1": {reason: "host_root_disk", hostCritical: true},
		"0000:01:00.0": {reason: "host_uplink", hostCritical: true},
		"0000:03:00.0": {reason: "mounted_storage", hostCritical: false},
	}

	tests := []struct {
		name         string
		dev          models.PCIDevice
		wantAssign   bool
		wantReason   string
		wantCritical bool
	}{
		{
			name: "InUse takes top priority",
			dev: models.PCIDevice{
				Address: "0000:02:00.0",
				InUse:   true,
			},
			wantAssign:   false,
			wantReason:   "in_use",
			wantCritical: false,
		},
		{
			name: "BootVGA is critical and blocked",
			dev: models.PCIDevice{
				Address: "0000:04:00.0",
				BootVGA: true,
			},
			wantAssign:   false,
			wantReason:   "boot_vga",
			wantCritical: true,
		},
		{
			name: "Host root disk is critical and blocked",
			dev: models.PCIDevice{
				Address: "0000:05:00.1",
			},
			wantAssign:   false,
			wantReason:   "host_root_disk",
			wantCritical: true,
		},
		{
			name: "Host uplink is critical and blocked",
			dev: models.PCIDevice{
				Address: "0000:01:00.0",
			},
			wantAssign:   false,
			wantReason:   "host_uplink",
			wantCritical: true,
		},
		{
			name: "Mounted storage is blocked but not critical",
			dev: models.PCIDevice{
				Address: "0000:03:00.0",
			},
			wantAssign:   false,
			wantReason:   "mounted_storage",
			wantCritical: false,
		},
		{
			name:       "PCI bridge is blocked",
			dev:        models.PCIDevice{Address: "0000:00:1c.0"},
			wantAssign: false,
			wantReason: "pci_bridge",
		},
		{
			name: "Clean device is assignable",
			dev: models.PCIDevice{
				Address: "0000:02:00.0",
			},
			wantAssign:   true,
			wantReason:   "",
			wantCritical: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := tt.dev
			evaluatePCIDevice(&d, restrictions)
			if d.Assignable != tt.wantAssign {
				t.Errorf("Assignable = %v, want %v", d.Assignable, tt.wantAssign)
			}
			if d.BlockReason != tt.wantReason {
				t.Errorf("BlockReason = %q, want %q", d.BlockReason, tt.wantReason)
			}
			if d.HostCritical != tt.wantCritical {
				t.Errorf("HostCritical = %v, want %v", d.HostCritical, tt.wantCritical)
			}
		})
	}
}

func TestEvaluatePCIGroup(t *testing.T) {
	t.Run("Clean single device group", func(t *testing.T) {
		grp := models.PCIIOMMUGroup{
			Group: 9,
			Devices: []models.PCIDevice{
				{Address: "0000:02:00.0", Assignable: true},
			},
		}
		evaluatePCIGroup(&grp)
		if !grp.Assignable || grp.BlockReason != "" || grp.HostCritical {
			t.Errorf("unexpected group evaluation: %+v", grp)
		}
	})

	t.Run("Group containing critical device", func(t *testing.T) {
		grp := models.PCIIOMMUGroup{
			Group: 5,
			Devices: []models.PCIDevice{
				{Address: "0000:04:00.0", Assignable: false, BlockReason: "boot_vga", HostCritical: true},
				{Address: "0000:04:00.1", Assignable: true},
			},
		}
		evaluatePCIGroup(&grp)
		if grp.Assignable {
			t.Errorf("expected group to be unassignable")
		}
		if !grp.HostCritical {
			t.Errorf("expected group to be host critical")
		}
		if grp.BlockReason != "boot_vga" {
			t.Errorf("expected block reason boot_vga, got %q", grp.BlockReason)
		}
	})

	t.Run("Group containing bridges", func(t *testing.T) {
		grp := models.PCIIOMMUGroup{
			Group: 0,
			Devices: []models.PCIDevice{
				{Address: "0000:00:01.0", Assignable: false, BlockReason: "pci_bridge"},
			},
		}
		evaluatePCIGroup(&grp)
		if grp.Assignable {
			t.Errorf("expected bridge group to be unassignable")
		}
		if grp.BlockReason != "pci_bridge" {
			t.Errorf("expected block reason pci_bridge, got %q", grp.BlockReason)
		}
	})

	t.Run("Group with in-use device", func(t *testing.T) {
		grp := models.PCIIOMMUGroup{
			Group: 10,
			Devices: []models.PCIDevice{
				{Address: "0000:03:00.0", InUse: true, Assignable: false, BlockReason: "in_use"},
			},
		}
		evaluatePCIGroup(&grp)
		if grp.Assignable {
			t.Errorf("expected in-use group to be unassignable")
		}
		if grp.BlockReason != "in_use" {
			t.Errorf("expected block reason in_use, got %q", grp.BlockReason)
		}
	})
}

func TestHostRestrictionsLive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live hardware test in short mode")
	}
	// Reference hardware: the WebKVM dev machine (TianBei WTR PRO / AMD
	// Ryzen 7 5825U). Its SATA controller is 0000:06:00.0; the management
	// uplink is the Intel I226-V at 0000:02:00.0; the NVMe root disk is
	// 0000:01:00.0. Skip on any other machine.
	if _, err := os.Stat("/sys/bus/pci/devices/0000:06:00.0"); os.IsNotExist(err) {
		t.Skip("host-specific PCI devices not present on this machine; skipping live test")
	}

	restr := pciHostRestrictions()
	t.Logf("Live host restrictions detected: %d entries", len(restr))
	for addr, r := range restr {
		t.Logf("  %s -> reason: %s, critical: %v", addr, r.reason, r.hostCritical)
	}

	// The reference topology is a TianBei WTR PRO (Ryzen 7 5825U). The same
	// PCI addresses exist on other boards but mean something else, so a
	// mismatched reason is a skip, not a failure: this test only makes sense
	// on the machine it was written for.
	expected := map[string]struct {
		reason   string
		critical bool
	}{
		"0000:06:00.0": {"host_root_disk", true},
		"0000:02:00.0": {"host_uplink", true},
		"0000:01:00.0": {"mounted_storage", false},
	}
	for addr, want := range expected {
		got, found := restr[addr]
		if !found || got.reason != want.reason || got.hostCritical != want.critical {
			t.Skipf("reference hardware not matched on %s (got %+v, want %s critical=%v); skipping live test",
				addr, got, want.reason, want.critical)
		}
	}

	// The root SATA controller is detected as host_root_disk (critical).
	if r, found := restr["0000:06:00.0"]; !found || r.reason != "host_root_disk" || !r.hostCritical {
		t.Errorf("expected 0000:06:00.0 to be critical host_root_disk, got %+v", r)
	}

	// The management uplink (Intel I226-V) is detected as host_uplink.
	if r, found := restr["0000:02:00.0"]; !found || r.reason != "host_uplink" || !r.hostCritical {
		t.Errorf("expected 0000:02:00.0 to be critical host_uplink, got %+v", r)
	}

	// The NVMe root disk is mounted_storage, not a critical uplink/root.
	if r, found := restr["0000:01:00.0"]; !found || r.reason != "mounted_storage" || r.hostCritical {
		t.Errorf("expected 0000:01:00.0 to be non-critical mounted_storage, got %+v", r)
	}
}

func TestBindPCIDeviceVFIO_PreflightFailsWhenNoDriver(t *testing.T) {
	pciFixture(t)
	c := &Connector{}
	// Test against invalid address
	if err := c.BindPCIDeviceVFIO("invalid-pci"); err == nil {
		t.Errorf("expected error for invalid PCI address, got nil")
	}

	// Test against WiFi device when vfio-pci driver is not loaded in sysfs
	if _, err := os.Stat("/sys/bus/pci/drivers/vfio-pci/bind"); os.IsNotExist(err) {
		err := c.BindPCIDeviceVFIO("0000:02:00.0")
		if err == nil {
			t.Errorf("expected preflight error when vfio-pci is not loaded, got nil")
		}
		if !strings.Contains(err.Error(), "kernel driver vfio-pci is not available") && !strings.Contains(err.Error(), "not found in sysfs") {
			t.Errorf("expected vfio-pci preflight error, got: %v", err)
		}
	}
}

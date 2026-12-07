package api

import (
	"testing"

	"webkvm/internal/models"
)

func TestBytesToGB_ExactCeiling(t *testing.T) {
	cases := []struct {
		name string
		in   int64
		want int64
	}{
		{"negative", -100, 0},
		{"zero", 0, 0},
		{"one_byte", 1, 1},
		{"exact_1GiB", 1 << 30, 1},
		{"1536MiB", 1536 * (1 << 20), 2},
		{"exact_5GiB", 5 * (1 << 30), 5},
		{"exact_1TiB", 1 << 40, 1024},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := bytesToGB(tc.in); got != tc.want {
				t.Errorf("bytesToGB(%d) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestEnforceDiskQuota_UnattributedUsageCannotBypassPoolQuotas(t *testing.T) {
	// VM without Disks detail falls back to vm.DiskGB under key "".
	vm := models.VM{ID: "vm1", DiskGB: 12}
	cur := vmTotalDiskByPool(vm)

	// Per-pool limit is 10 GB on "fast". The 12 GB of unattributed usage
	// must not leave free headroom on "fast".
	q := models.Quota{PoolQuotas: map[string]int{"fast": 10}}
	if err := enforceDiskQuota("u", q, cur, map[string]int64{"fast": 1}); err == nil {
		t.Fatalf("expected pool quota to be enforced when VM has unattributed DiskGB=%d, cur=%v", vm.DiskGB, cur)
	}

	// Global limit still counts unattributed usage too.
	qGlobal := models.Quota{MaxDiskGB: 15}
	if err := enforceDiskQuota("u", qGlobal, cur, map[string]int64{"fast": 3}); err != nil {
		t.Fatalf("12+3=15 should fit in global MaxDiskGB=15: %v", err)
	}
	if err := enforceDiskQuota("u", qGlobal, cur, map[string]int64{"fast": 4}); err == nil {
		t.Fatal("12+4=16 should exceed global MaxDiskGB=15")
	}
}

func TestVmTotalDisk_BlockAndZVolOnlyNotBilledViaFallback(t *testing.T) {
	cases := []struct {
		name string
		vm   models.VM
	}{
		{
			name: "block_type",
			vm: models.VM{
				DiskGB: 50,
				Disks: []models.DiskInfo{
					{Device: "disk", Type: "block", BlockDev: "/dev/sdb", SizeGB: 50},
				},
			},
		},
		{
			name: "zvol",
			vm: models.VM{
				DiskGB: 40,
				Disks: []models.DiskInfo{
					{Device: "disk", Type: "block", BlockDev: "/dev/zvol/tank/vm1", ZVol: "tank/vm1", SizeGB: 40},
				},
			},
		},
		{
			name: "zvol_with_cdrom",
			vm: models.VM{
				DiskGB: 40,
				Disks: []models.DiskInfo{
					{Device: "disk", Type: "block", ZVol: "tank/vm1", SizeGB: 40},
					{Device: "cdrom", Pool: "ISOS", SizeGB: 6},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := vmTotalDiskGB(tc.vm); got != 0 {
				t.Errorf("vmTotalDiskGB = %d, want 0 (block/zvol must not be billed via vm.DiskGB fallback)", got)
			}
			if byPool := vmTotalDiskByPool(tc.vm); len(byPool) != 0 {
				t.Errorf("vmTotalDiskByPool = %v, want empty map (block/zvol must not be billed via fallback)", byPool)
			}
		})
	}
}

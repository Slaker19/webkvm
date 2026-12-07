package incus

import "testing"

func TestRemoteIncusBackendDoesNotInspectLocalDeviceForPoolPath(t *testing.T) {
	b := &IncusBackend{}
	if got := b.localDeviceID("/var/lib/incus/storage-pools/remote"); got != 0 {
		t.Fatalf("remote pool DeviceID = %d, want unknown (0)", got)
	}
}

// Incus reports a dir pool's used space as the host filesystem's, and a null
// usage per volume, so a dir pool's allocation must stay unknown instead of
// showing the host's number on the pool card.
func TestPoolAllocationForDirIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		driver    string
		used      int64
		wantAlloc int64
		wantUnk   bool
	}{
		{"dir", 7 << 30, 0, true},
		{"zfs", 7 << 30, 7 << 30, false},
		{"btrfs", 0, 0, false},
	} {
		alloc, unknown := poolAllocation(tc.driver, tc.used)
		if alloc != tc.wantAlloc || unknown != tc.wantUnk {
			t.Errorf("%s: got (%d, %v), want (%d, %v)", tc.driver, alloc, unknown, tc.wantAlloc, tc.wantUnk)
		}
	}
}

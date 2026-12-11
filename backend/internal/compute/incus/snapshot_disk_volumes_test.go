package incus

import "testing"

func TestSnapshotDiskVolumesEmptyForIncus(t *testing.T) {
	refs, err := (&IncusBackend{}).SnapshotDiskVolumes("guest")
	if err != nil || len(refs) != 0 {
		t.Fatalf("refs=%v err=%v", refs, err)
	}
}

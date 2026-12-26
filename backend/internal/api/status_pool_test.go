package api

import (
	"testing"
	"time"

	"webkvm/internal/models"
	"webkvm/internal/netfile"
)

func TestStatusPoolUsageSkipsUnavailableMount(t *testing.T) {
	pools := []models.StoragePool{{Name: "down", Path: "/mnt/down", State: "unavailable"}, {Name: "slow", Path: "/mnt/slow", State: "active"}, {Name: "local", Path: "/local", State: "active"}}
	var waits []time.Duration
	got := statusPoolUsage(pools, func(path string, wait time.Duration) (netfile.Info, error) {
		if path == "/mnt/down" {
			t.Fatal("retried a known unavailable pool")
		}
		if wait <= 0 || wait > 400*time.Millisecond {
			t.Fatalf("unbounded wait %s", wait)
		}
		waits = append(waits, wait)
		var i netfile.Info
		if path == "/mnt/slow" {
			return i, netfile.ErrNoAnswer
		}
		i.Bsize = 4096
		i.Blocks = 100
		i.Bavail = 25
		return i, nil
	})
	if len(waits) != 2 || waits[1] > waits[0] || len(got) != 3 || got[0].TotalBytes != 0 || got[1].TotalBytes != 0 || got[2].UsedPct != 75 {
		t.Fatalf("waits %v, usage %+v", waits, got)
	}
}

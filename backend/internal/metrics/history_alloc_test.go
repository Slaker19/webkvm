package metrics

import (
	"runtime"
	"testing"
	"time"

	"webkvm/internal/models"
)

func TestHistoryQueryAllocations(t *testing.T) {
	store := NewTimeSeriesStore(t.TempDir())
	sample := vmMetrics(25, 50, 100, 200, 300, 400)
	now := time.Now().UTC().Truncate(time.Minute)
	for i := 1439; i >= 0; i-- {
		store.Record("vm-1", now.Add(-time.Duration(i)*time.Minute), sample)
	}
	allocations := testing.AllocsPerRun(5, func() {
		result, err := store.History("vm-1", 24*time.Hour)
		if err != nil || len(result.CPU.Points) != 1440 {
			t.Fatalf("incomplete history: %d points, %v", len(result.CPU.Points), err)
		}
		runtime.KeepAlive(result)
	})
	if allocations > 20 {
		t.Fatalf("24h history allocated %.0f times, want at most 20", allocations)
	}
}

func TestHistoryPreservesSparseSeries(t *testing.T) {
	store := NewTimeSeriesStore(t.TempDir())
	now := time.Now().UTC().Truncate(time.Minute)
	store.Record("vm-1", now.Add(-time.Minute), models.VMMetrics{
		CPU: models.MetricsSeries{Points: []models.MetricsSample{{V: 0}}},
	})
	store.Record("vm-1", now, models.VMMetrics{
		RAM: models.MetricsSeries{Points: []models.MetricsSample{{V: 50}}},
	})
	result, err := store.History("vm-1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.CPU.Points) != 1 || result.CPU.Points[0].V != 0 ||
		len(result.RAM.Points) != 1 || result.RAM.Points[0].V != 50 {
		t.Fatalf("missing and zero-valued samples were confused: %+v", result)
	}
	if result.DiskRead.Points == nil || len(result.DiskRead.Points) != 0 ||
		cap(result.DiskRead.Points) != 0 {
		t.Fatal("absent series must remain an empty array without a preallocated window")
	}
}

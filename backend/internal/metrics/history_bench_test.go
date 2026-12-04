package metrics

import (
	"fmt"
	"runtime"
	"testing"
	"time"
)

func BenchmarkHistoryRecord(b *testing.B) {
	for _, vmCount := range []int{1, 100} {
		b.Run(fmt.Sprintf("%dVMs", vmCount), func(b *testing.B) {
			store := NewTimeSeriesStore(b.TempDir())
			sample := vmMetrics(25, 50, 100, 200, 300, 400)
			at := time.Now().UTC()
			ids := make([]string, vmCount)
			for i := range ids {
				ids[i] = fmt.Sprintf("vm-%d", i)
				store.Record(ids[i], at, sample)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				store.Record(ids[i%vmCount], at, sample)
			}
		})
	}
}

func BenchmarkHistoryQuery(b *testing.B) {
	store := NewTimeSeriesStore(b.TempDir())
	now := time.Now().UTC().Truncate(time.Minute)
	sample := vmMetrics(25, 50, 100, 200, 300, 400)
	for i := 1439; i >= 0; i-- {
		store.Record("vm-1", now.Add(-time.Duration(i)*time.Minute), sample)
	}
	for _, window := range []time.Duration{time.Hour, 24 * time.Hour} {
		b.Run(window.String(), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				history, err := store.History("vm-1", window)
				if err != nil || len(history.CPU.Points) == 0 {
					b.Fatalf("history query failed: %v", err)
				}
				runtime.KeepAlive(history)
			}
		})
	}
}

// This measures allocations to fill the in-memory window, not server RSS or VM RAM.
func BenchmarkHistoryWindow(b *testing.B) {
	for i := 0; i < b.N; i++ {
		store := NewTimeSeriesStore("")
		for minute := 0; minute < MaxMinuteBuckets; minute++ {
			store.bucketAt(store.minutes, "vm-1", int64(minute), MaxMinuteBuckets)
		}
		for hour := 0; hour < MaxHourBuckets; hour++ {
			store.bucketAt(store.hours, "vm-1", int64(hour), MaxHourBuckets)
		}
		if len(store.minutes["vm-1"]) != MaxMinuteBuckets || len(store.hours["vm-1"]) != MaxHourBuckets {
			b.Fatal("incomplete history window")
		}
		runtime.KeepAlive(store)
	}
	b.ReportAllocs()
}

package metrics

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDeleteHistoryDoesNotRestoreDelayedSamples(t *testing.T) {
	dir := t.TempDir()
	s := NewTimeSeriesStore(dir)
	old := time.Now().Add(-2 * time.Hour)
	s.Record("old-vm", old, oneSample(42))
	s.Record("other-vm", old, oneSample(17))
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("old-vm"); err != nil {
		t.Fatal(err)
	}
	// A collector may finish a sample it began before deletion.
	s.Record("old-vm", old, oneSample(42))
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"history", "rollup"} {
		if _, err := os.Stat(filepath.Join(dir, "metrics", sub, "old-vm.jsonl")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: deleted history remains: %v", sub, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "metrics", sub, "other-vm.jsonl")); err != nil {
			t.Fatalf("%s: other VM history lost: %v", sub, err)
		}
	}
}

func TestDeleteHistoryRejectsUnsafeID(t *testing.T) {
	if err := NewTimeSeriesStore(t.TempDir()).Delete("../escape"); err == nil {
		t.Fatal("unsafe ID accepted")
	}
}

func TestDeleteHistoryAllowsNewInstanceWithSameName(t *testing.T) {
	s := NewTimeSeriesStore(t.TempDir())
	if err := s.Delete("container"); err != nil {
		t.Fatal(err)
	}
	s.Record("container", time.Now().Add(time.Second), oneSample(10))
	history, err := s.History("container", time.Hour)
	if err != nil || len(history.CPU.Points) != 1 {
		t.Fatalf("new instance has no history: %+v, %v", history.CPU.Points, err)
	}
}

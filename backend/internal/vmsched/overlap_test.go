package vmsched

import (
	"errors"
	"testing"
	"time"
)

// A snapshot that takes longer than its period must neither pile up nor hold
// the edition of schedules.
func TestSlowSnapshotDoesNotPileUp(t *testing.T) {
	store := NewStore(t.TempDir())
	if err := store.Set("n", "vm", Schedule{SnapshotCron: "0 0 1 1 *", SnapshotMax: 2}); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}, 5), make(chan struct{})
	s := NewScheduler(store, nil, func(string) (Snapshotter, error) { started <- struct{}{}; <-release; return nil, errors.New("off") }, nil)
	fire := s.fireSnapshot("n", "vm", 2)
	done := make(chan struct{})
	go func() { fire(); close(done) }()
	<-started
	fire() // returns at once
	if len(started) != 0 {
		t.Fatal("two snapshots of the same VM at once")
	}
	close(release)
	<-done
	go fire()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the schedule did not run again")
	}
}

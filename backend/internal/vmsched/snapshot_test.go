package vmsched

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

// snapHost is a hypervisor whose disks are busy for the first calls.
type snapHost struct {
	snaps []models.Snapshot
	busy  int
	keeps string // a snapshot it cannot delete
	calls int
	onErr func()
}

func (h *snapHost) free() error {
	h.calls++
	if h.busy > 0 {
		h.busy--
		if h.onErr != nil {
			h.onErr()
		}
		return fmt.Errorf("snapshot: %w", compute.ErrDisksBusy)
	}
	return nil
}

func (h *snapHost) CreateSnapshot(_ string, req models.CreateSnapshotRequest) (models.Snapshot, error) {
	if err := h.free(); err != nil {
		return models.Snapshot{}, err
	}
	snap := models.Snapshot{ID: req.Name, Name: req.Name, CreationTime: time.Now().Unix()}
	h.snaps = append(h.snaps, snap)
	return snap, nil
}

func (h *snapHost) ListSnapshots(string) ([]models.Snapshot, error) {
	return slices.Clone(h.snaps), nil
}

func (h *snapHost) DeleteSnapshot(_, id string) (int64, error) {
	if err := h.free(); err != nil {
		return 0, err
	}
	if id == h.keeps {
		return 0, compute.ErrSnapshotHasChildren
	}
	h.snaps = slices.DeleteFunc(h.snaps, func(s models.Snapshot) bool { return s.ID == id })
	return 0, nil
}

func (h *snapHost) scheduler(t *testing.T) *Scheduler {
	t.Helper()
	store := NewStore(t.TempDir())
	if err := store.Set("n", "vm", Schedule{SnapshotCron: "0 0 1 1 *", SnapshotMax: 2}); err != nil {
		t.Fatal(err)
	}
	s := NewScheduler(store, nil, func(string) (Snapshotter, error) { return h, nil }, nil)
	s.busyRetry = time.Millisecond
	return s
}

func old(names ...string) (out []models.Snapshot) {
	for i, name := range names {
		out = append(out, models.Snapshot{ID: name, Name: name, CreationTime: int64(i + 1)})
	}
	return out
}

func (h *snapHost) left() (names []string) {
	for _, s := range h.snaps[:len(h.snaps)-1] { // but the one just made
		names = append(names, s.Name)
	}
	return names
}

func TestAutomaticSnapshotsKeepTheNewest(t *testing.T) {
	h := &snapHost{snaps: old("auto-1", "mine", "auto-2", "auto-3")}
	if err := h.scheduler(t).autoSnapshot("n", "vm", 2); err != nil {
		t.Fatal(err)
	}
	if got := h.left(); !slices.Equal(got, []string{"mine", "auto-3"}) {
		t.Errorf("left %v", got)
	}
	// One that cannot go does not keep the others.
	h = &snapHost{snaps: old("auto-1", "auto-2", "auto-3"), keeps: "auto-1"}
	if err := h.scheduler(t).autoSnapshot("n", "vm", 2); err != nil {
		t.Fatal(err)
	}
	if got := h.left(); !slices.Equal(got, []string{"auto-1", "auto-3"}) {
		t.Errorf("left %v", got)
	}
}

// A backup of a big VM lasts longer than libvirt waits for its lock.
func TestAutomaticSnapshotWaitsForTheDisks(t *testing.T) {
	h := &snapHost{snaps: old("auto-1", "auto-2"), busy: 3}
	if err := h.scheduler(t).autoSnapshot("n", "vm", 2); err != nil {
		t.Fatal(err)
	}
	if got := h.left(); !slices.Equal(got, []string{"auto-2"}) || h.calls != 5 {
		t.Errorf("left %v after %d calls", got, h.calls)
	}
	// Not once its schedule is gone.
	h = &snapHost{busy: 1000}
	s := h.scheduler(t)
	h.onErr = func() { _ = s.store.Set("n", "vm", Schedule{}) }
	if err := s.autoSnapshot("n", "vm", 2); !errors.Is(err, compute.ErrDisksBusy) || h.calls != 1 {
		t.Errorf("err = %v after %d calls", err, h.calls)
	}
}

package vmsched

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

const (
	autoSnapshotPrefix = "auto-"
	// A backup, a move or a merge may have the disks of the VM when the time
	// of its snapshot comes, for hours if they are big.
	busyRetry = 30 * time.Second
	busyLimit = 12 * time.Hour
)

// Snapshotter is what automatic snapshots need from the hypervisor of a node.
type Snapshotter interface {
	CreateSnapshot(vmID string, req models.CreateSnapshotRequest) (models.Snapshot, error)
	ListSnapshots(vmID string) ([]models.Snapshot, error)
	DeleteSnapshot(vmID, snapID string) (int64, error)
}

// SnapshotterFunc returns the hypervisor of a node.
type SnapshotterFunc func(nodeID string) (Snapshotter, error)

func (s *Scheduler) fireSnapshot(nodeID, vmID string, maxKeep int) func() {
	return func() {
		if s.snapshotter == nil || !s.wantsSnapshots(nodeID, vmID) {
			return
		}
		key := ScopeKey(nodeID, vmID)
		if _, busy := s.snapping.LoadOrStore(key, true); busy {
			s.logger.Warn("vmsched_snapshot_skipped", "node", nodeID, "vm", vmID, "reason", "the previous one is still running")
			return
		}
		defer s.snapping.Delete(key)
		if err := s.autoSnapshot(nodeID, vmID, maxKeep); err != nil {
			s.logger.Warn("vmsched_snapshot_failed", "node", nodeID, "vm", vmID, "err", err)
		} else {
			s.logger.Info("vmsched_snapshot_success", "node", nodeID, "vm", vmID)
		}
	}
}

func (s *Scheduler) wantsSnapshots(nodeID, vmID string) bool {
	return s.store.Get(nodeID, vmID).SnapshotCron != ""
}

// autoSnapshot creates a snapshot and deletes the oldest automatic ones, so
// that maxKeep are left.
func (s *Scheduler) autoSnapshot(nodeID, vmID string, maxKeep int) error {
	be, err := s.snapshotter(nodeID)
	if err != nil {
		return err
	}
	if err := s.whileBusy(nodeID, vmID, func() error {
		_, err := be.CreateSnapshot(vmID, models.CreateSnapshotRequest{
			Name:        autoSnapshotPrefix + time.Now().Format("20060102-150405"),
			Description: "Automated snapshot by scheduler",
		})
		return err
	}); err != nil {
		return err
	}
	snaps, err := be.ListSnapshots(vmID)
	if err != nil {
		return err
	}
	snaps = slices.DeleteFunc(snaps, func(snap models.Snapshot) bool {
		return !strings.HasPrefix(snap.Name, autoSnapshotPrefix)
	})
	slices.SortStableFunc(snaps, func(a, b models.Snapshot) int { return cmp.Compare(a.CreationTime, b.CreationTime) })
	var failed error
	var blocked []string
	for _, snap := range snaps[:max(len(snaps)-maxKeep, 0)] {
		err := s.whileBusy(nodeID, vmID, func() error {
			_, err := be.DeleteSnapshot(vmID, cmp.Or(snap.ID, snap.Name))
			return err
		})
		if errors.Is(err, compute.ErrSnapshotHasChildren) || errors.Is(err, compute.ErrSnapshotParentFirst) {
			blocked = append(blocked, snap.Name)
		} else if err != nil {
			failed = errors.Join(failed, fmt.Errorf("delete %s: %w", snap.Name, err))
		}
	}
	if len(blocked) > 0 {
		s.logger.Warn("auto_snapshot_retention_blocked", "vm", vmID, "snapshots", blocked, "reason", "libvirt cannot remove them from under newer ones, or over one made with the VM off")
	}
	return failed
}

// whileBusy repeats do until the disks of the VM are free, unless its schedule
// is removed meanwhile.
func (s *Scheduler) whileBusy(nodeID, vmID string, do func() error) error {
	for start := time.Now(); ; time.Sleep(s.busyRetry) {
		err := do()
		if !errors.Is(err, compute.ErrDisksBusy) || time.Since(start) > busyLimit || !s.wantsSnapshots(nodeID, vmID) {
			return err
		}
	}
}

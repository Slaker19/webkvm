package api

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"webkvm/internal/models"
	"webkvm/internal/volumes"
)

// volumeOwnershipScan is held by whoever goes through all the volumes.
var volumeOwnershipScan sync.Mutex

// recordVMDiskOwners sets the ownership of newly created disks. Callers
// must exclude requests that attach an existing volume.
func (h *Handler) recordVMDiskOwners(vm models.VM, owner string) error {
	if h.volumeOwners == nil || owner == "" || vm.Hypervisor == "incus" {
		return nil
	}
	for _, d := range vm.Disks {
		if d.Device != "disk" || d.Pool == "" || d.Source == "" {
			continue
		}
		name := filepath.Base(d.Source)
		if name == "" || name == "/" || name == "." {
			continue
		}
		if err := h.volumeOwners.Set(d.Pool, name, volumes.Owner{
			Owner: owner, CreatedAt: time.Now().UTC(), Capacity: d.SizeGB << 30,
		}); err != nil {
			return fmt.Errorf("register disk %s/%s: %w", d.Pool, name, err)
		}
	}
	return nil
}

// migrateVolumeOwnership fills the volume registry from the evidence the
// backend already has, once per start. It runs in the background: until it
// finishes, requireVolumeAccess falls back to the attachment rule, which is
// exactly the behaviour that existed before ownership was recorded, so no
// user is blocked while the scan runs.
//
// It never guesses. A volume it cannot attribute stays unregistered, which
// means admin-only, and the startup log says how many there are.
func (h *Handler) migrateVolumeOwnership() {
	// Best-effort: a partially wired backend (test fakes embed a nil
	// compute.Backend) must not take the process down from a background
	// goroutine.
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("volume_ownership_migration_panicked", "panic", r)
		}
	}()
	if h.volumeOwners == nil || h.compute == nil {
		return
	}
	volumeOwnershipScan.Lock()
	defer volumeOwnershipScan.Unlock()
	known := h.volumeOwners.List()
	pools, err := h.compute.ListStoragePools()
	if err != nil {
		slog.Warn("volume_ownership_migration_skipped", "err", err)
		return
	}
	poolVols := make(map[string][]models.StorageVolume, len(pools))
	for _, p := range pools {
		if vols, err := h.compute.ListStorageVolumes(p.Name); err == nil {
			// An empty directory can be the mount point of an offline disk.
			// Keep its ownership records until the backing store is known.
			if len(vols) == 0 && ((p.State != "running" && p.State != "active") || p.Type == "dir" || p.UsageUnknown) {
				continue
			}
			poolVols[p.Name] = vols
		}
	}
	rep, err := h.volumeOwners.Migrate(known, poolVols, h.compute.FindVolumeAttachments, func(id string) (volumes.VMInfo, error) {
		vm, err := h.compute.GetDomain(id)
		if err != nil {
			return volumes.VMInfo{}, err
		}
		info := volumes.VMInfo{ID: id, Owner: vm.OwnerID}
		if meta, err := h.compute.GetVMMeta(id); err == nil {
			info.Groups = meta.Groups
		}
		return info, nil
	})
	if err != nil {
		slog.Warn("volume_ownership_migration_failed", "err", err)
		return
	}
	slog.Info("volume_ownership_migrated",
		"assigned", rep.Assigned, "conflict", rep.Conflict,
		"unassigned", rep.Unassigned, "removed", rep.Removed, "backfilled", rep.Backfilled)
}

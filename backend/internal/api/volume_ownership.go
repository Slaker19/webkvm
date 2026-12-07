package api

import (
	"log/slog"
	"path/filepath"
	"time"

	"webkvm/internal/models"
	"webkvm/internal/volumes"
)

// recordVMDiskOwners registers the disks an instance was just created with
// as owned by `owner`. It only claims volumes that have no entry yet, so a
// disk that already belongs to somebody (an existing disk reused by an
// admin) keeps its owner instead of being silently reassigned.
func (h *Handler) recordVMDiskOwners(vm models.VM, owner string) {
	if h.volumeOwners == nil || owner == "" || vm.Hypervisor == "incus" {
		return
	}
	for _, d := range vm.Disks {
		if d.Device != "disk" || d.Pool == "" || d.Source == "" {
			continue
		}
		name := filepath.Base(d.Source)
		if name == "" || name == "/" || name == "." {
			continue
		}
		if _, ok := h.volumeOwners.Get(d.Pool, name); ok {
			continue
		}
		_ = h.volumeOwners.Set(d.Pool, name, volumes.Owner{
			Owner: owner, CreatedAt: time.Now().UTC(), Capacity: d.SizeGB << 30,
		})
	}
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
	pools, err := h.compute.ListStoragePools()
	if err != nil {
		slog.Warn("volume_ownership_migration_skipped", "err", err)
		return
	}
	poolVols := make(map[string][]string, len(pools))
	for _, p := range pools {
		vols, err := h.compute.ListStorageVolumes(p.Name)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(vols))
		for _, v := range vols {
			names = append(names, v.Name)
		}
		if len(names) > 0 {
			poolVols[p.Name] = names
		}
	}
	rep, err := h.volumeOwners.Migrate(poolVols, h.compute.FindVolumeAttachments, func(id string) (volumes.VMInfo, error) {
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
		"unassigned", rep.Unassigned, "removed", rep.Removed)
}

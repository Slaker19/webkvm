package api

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/audit"
	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/volumes"
)

// Moving storage between pools.
//
// Both handlers enqueue a job and answer 202: a multi-gigabyte copy far
// outlives an HTTP request, and a client that polls the job can show
// real progress instead of a spinner that may or may not still be
// attached to live work.
//
// Everything that can be decided synchronously IS decided synchronously
// — RBAC, pool purpose, free space, whether the instance is running.
// Those failures must reach the operator as a status code they can act
// on, not as a job that dies quietly two minutes later.

// moveErrStatus maps a move failure to the HTTP status that describes
// it. Left at 500 only for genuinely unexpected errors.
func moveErrStatus(err error) int {
	switch {
	case errors.Is(err, compute.ErrDomainMustBeStoppedToMove),
		errors.Is(err, compute.ErrSamePool),
		errors.Is(err, compute.ErrVolumeInUse),
		errors.Is(err, compute.ErrVolumeHasDependents),
		errors.Is(err, compute.ErrBackingCheckUnavailable),
		errors.Is(err, compute.ErrInsufficientSpace):
		return http.StatusConflict
	case errors.Is(err, compute.ErrCrossBackendMove):
		return http.StatusBadRequest
	case errors.Is(err, compute.ErrNotImplemented):
		return http.StatusNotImplemented
	}
	return http.StatusInternalServerError
}

// assertMoveAllowed runs the checks shared by both move endpoints:
// the caller's pool ACL, and that the destination exists and is usable.
func (h *Handler) assertMoveAllowed(w http.ResponseWriter, r *http.Request, pools ...string) bool {
	owner, role, _ := audit.FromRequest(r)
	if role != models.RoleAdmin {
		u, uerr := h.userStore.Get(owner)
		if uerr != nil {
			jsonErr(w, http.StatusUnauthorized, "user not found")
			return false
		}
		// Both ends are checked. Authorising only the destination would
		// let a user move data OUT of a pool they were never granted.
		for _, p := range pools {
			if p == "" {
				continue
			}
			if err := assertPoolAllowed(u, p); err != nil {
				jsonErr(w, http.StatusForbidden, err.Error())
				return false
			}
		}
	}
	return true
}

// MoveVMStorage relocates every disk of a VM (or a container's root) to
// another pool of the same hypervisor.
func (h *Handler) MoveVMStorage(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Pool string `json:"pool"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	destPool := strings.TrimSpace(req.Pool)
	if destPool == "" {
		jsonErr(w, http.StatusBadRequest, "a destination pool is required")
		return
	}

	vm, err := h.compute.GetDomain(id)
	if err != nil {
		jsonErr(w, http.StatusNotFound, "instance not found")
		return
	}
	if !h.assertMoveAllowed(w, r, destPool) {
		return
	}

	// The destination has to suit what is being moved: a container
	// belongs in a container pool, a VM in a disk pool. Checking the
	// purpose here turns a deep backend failure into an immediate 400.
	purpose, ok := h.lookupPoolPurpose(destPool)
	if !ok {
		jsonErr(w, http.StatusBadRequest, fmt.Sprintf("storage pool %q does not exist", destPool))
		return
	}
	wantPurpose := compute.PoolPurposeDisk
	if isContainerVM(vm) {
		wantPurpose = compute.PoolPurposeContainer
	}
	// A template pool is the one place a VM may live that is not a disk
	// pool, and only if the VM is actually flagged as a template. This
	// is what the "template" purpose means in practice: a shelf for the
	// golden images, kept apart from the disks that are in daily use.
	//
	// Containers are excluded: Incus owns their storage and has no
	// notion of a libvirt template pool.
	if !compute.HasPurpose(purpose, wantPurpose) {
		if isContainerVM(vm) || !compute.HasPurpose(purpose, compute.PoolPurposeTemplate) {
			jsonErr(w, http.StatusBadRequest, fmt.Sprintf(
				"pool %q cannot hold a %s", destPool, instanceKind(vm)))
			return
		}
		meta, merr := h.compute.GetVMMeta(id)
		if merr != nil || !meta.Template {
			jsonErr(w, http.StatusBadRequest, fmt.Sprintf(
				"pool %q only holds templates; mark %q as a template first", destPool, id))
			return
		}
	}

	// Refusing a running instance up front is friendlier than letting
	// the backend discover it: the operator gets the reason before any
	// job appears in their list.
	if vm.State == models.VMStateRunning || vm.State == models.VMStatePaused {
		jsonErr(w, http.StatusConflict, compute.ErrDomainMustBeStoppedToMove.Error())
		return
	}
	if !isContainerVM(vm) {
		snaps, err := h.compute.ListSnapshots(id)
		if err != nil {
			h.vmActionErr(w, err, nil)
			return
		}
		if len(snaps) > 0 {
			h.vmActionErr(w, compute.ErrHasSnapshotsToMove, nil)
			return
		}
	}

	user, role, ip := audit.FromRequest(r)
	// A cross-pool move keeps the user's bytes, so only the destination
	// pool's cap applies; the global disk cap is unchanged by a move.
	if role != models.RoleAdmin {
		if gb := vmTotalDiskGB(vm); gb > 0 {
			if qerr := h.checkPoolQuota(user, destPool, gb); qerr != nil {
				jsonErr(w, http.StatusConflict, qerr.Error())
				return
			}
		}
	}
	// Ownership follows the disk: leaving the entry behind in the source
	// pool left the moved volume ownerless (ownerless means admin-only).
	type carriedOwner struct {
		srcPool, name string
		owner         volumes.Owner
	}
	var carried []carriedOwner
	if h.volumeOwners != nil {
		for _, d := range vm.Disks {
			if d.Device != "disk" || d.Pool == "" || d.Name == "" {
				continue
			}
			if o, ok := h.volumeOwners.Get(d.Pool, d.Name); ok {
				carried = append(carried, carriedOwner{srcPool: d.Pool, name: d.Name, owner: o})
			}
		}
	}
	job := submitJobWithPool(jobOwner(r), fmt.Sprintf("move %s → %s", id, destPool), destPool, func(progress func(float64, string)) (any, error) {
		var commit func([]models.VolumeRelocation) error
		if h.volumeOwners != nil && h.remote == nil && !isContainerVM(vm) {
			state := h.deployState()
			commit = func(disks []models.VolumeRelocation) error {
				state.storageMoveMu.Lock()
				defer state.storageMoveMu.Unlock()
				return h.volumeOwners.Relocate(disks)
			}
		}
		if err := h.compute.MoveDomainStorage(id, destPool, progress, commit); err != nil {
			return nil, err
		}
		if commit == nil {
			for _, ov := range carried {
				_ = h.volumeOwners.Set(destPool, ov.name, ov.owner)
				_ = h.volumeOwners.Delete(ov.srcPool, ov.name)
			}
		}
		return map[string]any{"vm": id, "pool": destPool}, nil
	})

	if h.audit != nil {
		h.audit.Log(audit.Entry{
			User: user, Role: role, IP: ip, Action: "vm.move_storage",
			Resource: id, Detail: map[string]any{"pool": destPool, "job": job.ID},
		})
	}
	jsonResp(w, http.StatusAccepted, job)
}

// MoveVolume relocates a single volume or ISO between two pools.
func (h *Handler) MoveVolume(w http.ResponseWriter, r *http.Request) {
	srcPool := chi.URLParam(r, "pool")
	volName := chi.URLParam(r, "name")
	var req struct {
		Pool    string `json:"pool"`
		NewName string `json:"new_name,omitempty"`
		Copy    bool   `json:"copy,omitempty"`
		Kind    string `json:"kind,omitempty"` // "disk" (default) or "iso"
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	destPool := strings.TrimSpace(req.Pool)
	if destPool == "" {
		jsonErr(w, http.StatusBadRequest, "a destination pool is required")
		return
	}
	if destPool == srcPool {
		jsonErr(w, http.StatusConflict, compute.ErrSamePool.Error())
		return
	}
	kind := req.Kind
	if kind == "" {
		kind = "disk"
	}
	if kind != "disk" && kind != "iso" {
		jsonErr(w, http.StatusBadRequest, `kind must be "disk" or "iso"`)
		return
	}
	if req.NewName != "" {
		// Same filename rules as a rename: no separators, no "..", no
		// control characters. A move must not be a way to write outside
		// the destination pool.
		safe, nerr := safeISOFilename(req.NewName)
		if nerr != nil {
			jsonErr(w, http.StatusBadRequest, nerr.Error())
			return
		}
		req.NewName = safe
	}
	if !h.assertMoveAllowed(w, r, srcPool, destPool) {
		return
	}

	// Authorize the source independently of the requested kind. Pools may
	// serve both disks and ISOs, and a media filename does not prove sharing.
	ok, err := h.requireVolumeAccess(r, srcPool, volName)
	if err != nil {
		if errors.Is(err, compute.ErrVolumeNotFound) {
			jsonErr(w, http.StatusNotFound, err.Error())
		} else {
			jsonErr(w, http.StatusBadGateway, "could not verify volume attachments: "+err.Error())
		}
		return
	}
	if !ok {
		jsonErr(w, http.StatusForbidden, "access denied: the volume belongs to another user, or it is not attached to a VM you can access")
		return
	}

	// Copying leaves the source and its backing relationships in place.
	if kind == "disk" && !req.Copy && h.assertNoBackingDependents(w, fmt.Sprintf("volume %s/%s", srcPool, volName), srcPool, volName) {
		return
	}

	// An ISO belongs in an ISO pool and a disk in a disk pool. Mixing
	// them is exactly the kind of silent misfiling this whole feature
	// exists to avoid.
	//
	// A cached base cloud image is the one disk that a template pool
	// may also hold: it is a golden image, not a disk in daily use,
	// which is what the template purpose is for. The check mirrors
	// baseImagePoolPurpose so the move endpoint and the Image Hub
	// agree on where an image is allowed to live.
	wantPurpose := compute.PoolPurposeDisk
	if kind == "iso" {
		wantPurpose = compute.PoolPurposeISO
	}
	isBaseImage := kind == "disk" && isBaseImageFilename(volName)
	for _, p := range []string{srcPool, destPool} {
		purpose, ok := h.lookupPoolPurpose(p)
		if !ok {
			jsonErr(w, http.StatusBadRequest, fmt.Sprintf("storage pool %q does not exist", p))
			return
		}
		if isBaseImage {
			if !baseImagePoolPurpose(purpose) {
				jsonErr(w, http.StatusBadRequest, fmt.Sprintf(
					"pool %q is not designated for disk or template files", p))
				return
			}
			continue
		}
		if !compute.HasPurpose(purpose, wantPurpose) {
			jsonErr(w, http.StatusBadRequest, fmt.Sprintf(
				"pool %q is not designated for %s files", p, kind))
			return
		}
	}

	user, role, ip := audit.FromRequest(r)
	// A copy creates new bytes and must fit the user's disk quota; a move
	// keeps the same bytes, so only the destination pool's own cap applies.
	if role != models.RoleAdmin && kind == "disk" {
		if v, verr := h.compute.GetStorageVolume(srcPool, volName); verr == nil && v.Capacity > 0 {
			gb := v.Capacity >> 30
			if gb < 1 {
				gb = 1
			}
			var qerr error
			if req.Copy {
				qerr = h.checkDiskQuota(user, map[string]int64{destPool: gb})
			} else {
				qerr = h.checkPoolQuota(user, destPool, gb)
			}
			if qerr != nil {
				jsonErr(w, http.StatusConflict, qerr.Error())
				return
			}
		}
	}
	verb := "move"
	if req.Copy {
		verb = "copy"
	}
	job := submitJobWithPool(
		jobOwner(r), fmt.Sprintf("%s %s → %s", verb, volName, destPool), destPool,
		func(progress func(float64, string)) (any, error) {
			if isBaseImage {
				imageID := strings.TrimSuffix(strings.TrimPrefix(volName, "base-"), ".qcow2")
				release := h.acquireDeployLock("base-image:" + imageID)
				defer release()
			}
			access := func() error {
				if kind != "disk" {
					return nil
				}
				ok, err := h.requireVolumeAccess(r, srcPool, volName)
				if err != nil {
					return fmt.Errorf("recheck source volume access: %w", err)
				}
				if !ok {
					return errors.New("access to the source volume is no longer allowed")
				}
				return nil
			}
			if err := access(); err != nil {
				return nil, err
			}
			destName := cmp.Or(req.NewName, volName)
			relocated := false
			relocate := func() {
				relocated = true
				if h.volumeOwners == nil {
					return
				}
				next := volumes.Owner{CreatedAt: time.Now().UTC()}
				if req.Copy {
					// A copy is a new volume made by the caller, even when
					// the source was reachable through a group.
					next.Owner = user
				} else if prev, ok := h.volumeOwners.Get(srcPool, volName); ok {
					next.Owner, next.Groups = prev.Owner, prev.Groups
				}
				_ = h.volumeOwners.Set(destPool, destName, next)
				if !req.Copy {
					_ = h.volumeOwners.Delete(srcPool, volName)
				}
			}
			err := h.compute.MoveVolume(srcPool, volName, destPool, compute.MoveVolumeOpts{
				Kind:       kind,
				NewName:    req.NewName,
				KeepSource: req.Copy,
				OnProgress: progress,
				Commit: func(last func() error) error {
					// The copy may have taken hours, and the name may be
					// of somebody else's disk by now.
					state := h.deployState()
					state.storageMoveMu.Lock()
					defer state.storageMoveMu.Unlock()
					if err := access(); err != nil {
						return err
					}
					if err := last(); err != nil {
						return err
					}
					relocate()
					return nil
				},
			})
			if err != nil {
				return nil, err
			}
			if !relocated {
				relocate()
			}
			if h.volumeOwners != nil {
				if v, err := h.compute.GetStorageVolume(destPool, destName); err == nil {
					if o, ok := h.volumeOwners.Get(destPool, destName); ok {
						o.Capacity = v.Capacity
						_ = h.volumeOwners.Set(destPool, destName, o)
					}
				}
			}
			return map[string]any{"volume": volName, "pool": destPool, "copied": req.Copy}, nil
		})

	if h.audit != nil {
		h.audit.Log(audit.Entry{
			User: user, Role: role, IP: ip, Action: "storage.volume_" + verb,
			Resource: srcPool + "/" + volName,
			Detail: map[string]any{
				"dest_pool": destPool, "kind": kind, "job": job.ID, "new_name": req.NewName,
			},
		})
	}
	jsonResp(w, http.StatusAccepted, job)
}

// isContainerVM reports whether an instance is an Incus container.
func isContainerVM(vm models.VM) bool {
	return strings.EqualFold(vm.Type, "container") || strings.EqualFold(vm.Type, "lxc")
}

func instanceKind(vm models.VM) string {
	if isContainerVM(vm) {
		return "container"
	}
	return "VM"
}

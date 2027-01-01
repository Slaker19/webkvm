package api

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/models"
)

var validSnapshotNameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)

func isValidSnapshotName(name string) bool {
	return validSnapshotNameRe.MatchString(name)
}

// SnapshotWithVM is a models.Snapshot tagged with the VM it belongs
// to, for the cross-fleet snapshots view.
type SnapshotWithVM struct {
	models.Snapshot
	VMID   string `json:"vm_id"`
	VMName string `json:"vm_name"`
}

// Serialize policy edits and snapshot replacement with restore's check
// and mutation. The deployment lock table is shared with node handlers;
// use a separate key space from VM names.
func (h *Handler) lockSnapshotPolicy(id string) (func(), error) {
	if backend, ok := h.compute.(interface {
		CanonicalDomainID(string) (string, error)
	}); ok {
		canonical, err := backend.CanonicalDomainID(id)
		if err != nil {
			return nil, err
		}
		id = canonical
	}
	return h.acquireDeployLock("\x00snapshot-policy:" + id), nil
}

func (h *Handler) ListSnapshots(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	op, release, err := h.operatorFor(r.URL.Query().Get("node"))
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	defer release()
	snaps, err := op.ListSnapshots(id)
	if err != nil {
		if errors.Is(err, compute.ErrNotImplemented) {
			jsonResp(w, http.StatusOK, []models.Snapshot{})
			return
		}
		if isNotFoundError(err) {
			jsonErr(w, http.StatusNotFound, err.Error())
			return
		}
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if snaps == nil {
		snaps = []models.Snapshot{}
	}
	jsonResp(w, http.StatusOK, snaps)
}

// ListAllSnapshots aggregates snapshots across every VM. This is N+1
// over libvirt (one ListSnapshots call per domain), which is fine at
// the domain counts this product targets (homelab/small-team, not a
// hyperscaler); a VM whose snapshot list fails to load is skipped
// rather than failing the whole request, so one broken domain doesn't
// take down the fleet view.
func (h *Handler) ListAllSnapshots(w http.ResponseWriter, r *http.Request) {
	vms, err := h.compute.ListDomains()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Scope to the caller's own/group/tag VMs. Without this the fleet
	// snapshot view leaked every VM's snapshot names to any viewer.
	vms = h.filterVMsByACL(r, vms)

	var mu sync.Mutex
	out := make([]SnapshotWithVM, 0, len(vms))
	var wg sync.WaitGroup
	// Limit concurrency to avoid hammering the backend unnecessarily.
	// 10 concurrent requests strikes a good balance for libvirt.
	sem := make(chan struct{}, 10)

	for _, vm := range vms {
		wg.Add(1)
		go func(vm models.VM) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			snaps, err := h.compute.ListSnapshots(vm.ID)
			if err != nil {
				return
			}

			if len(snaps) > 0 {
				mu.Lock()
				for _, s := range snaps {
					out = append(out, SnapshotWithVM{Snapshot: s, VMID: vm.ID, VMName: vm.Name})
				}
				mu.Unlock()
			}
		}(vm)
	}

	wg.Wait()

	jsonResp(w, http.StatusOK, map[string]any{"snapshots": out})
}

func (h *Handler) CreateSnapshot(w http.ResponseWriter, r *http.Request) {
	if err := h.requirePermission(r, "snapshots"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	var req models.CreateSnapshotRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Name == "" {
		jsonErr(w, http.StatusBadRequest, "name is required")
		return
	}
	if !isValidSnapshotName(req.Name) {
		jsonErr(w, http.StatusBadRequest, "snapshot name must be 1-64 characters of letters, digits, '.', '_' or '-' and start with a letter, digit or '_'")
		return
	}
	// A memory (RAM+disk) snapshot can take a while on a busy VM; run it
	// as a background job so the request returns immediately (202) and
	// the client polls /api/jobs/{id}.
	job := submitJob(jobOwner(r), "snapshot:"+req.Name, func() (any, error) {
		unlock, err := h.lockSnapshotPolicy(id)
		if err != nil {
			return nil, err
		}
		defer unlock()
		snap, err := h.compute.CreateSnapshot(id, req)
		if err != nil {
			return nil, err
		}
		h.audit.Log(auditFor(r, "vm.snapshot_create", id, map[string]interface{}{
			"snap":            snap.Name,
			"allocated_bytes": snap.SizeAtSnapBytes,
		}))
		return snap, nil
	})
	jsonResp(w, http.StatusAccepted, map[string]string{"job": job.ID})
}

func (h *Handler) DeleteSnapshot(w http.ResponseWriter, r *http.Request) {
	if err := h.requirePermission(r, "snapshots"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	sid := chi.URLParam(r, "sid")
	unlock, err := h.lockSnapshotPolicy(id)
	if err != nil {
		h.vmActionErr(w, err, nil)
		return
	}
	defer unlock()
	withoutWriteTimeout(w) // merging a big disk takes hours
	allocated, err := h.compute.DeleteSnapshot(id, sid)
	if err != nil {
		if isSnapshotNotFound(err) {
			jsonErr(w, http.StatusNotFound, "snapshot not found")
			return
		}
		if errors.Is(err, compute.ErrSnapshotHasChildren) {
			jsonErrCode(w, http.StatusConflict, "snapshot_has_children", "this snapshot cannot be deleted while it has newer snapshots; delete the newest ones first")
			return
		}
		if errors.Is(err, compute.ErrSnapshotParentFirst) {
			jsonErrCode(w, http.StatusConflict, "snapshot_parent_first", err.Error())
			return
		}
		if errors.Is(err, compute.ErrVolumeHasDependents) {
			jsonErrCode(w, http.StatusConflict, "snapshot_has_dependents", "other disks depend on this snapshot: "+strings.TrimPrefix(err.Error(), compute.ErrVolumeHasDependents.Error()+": "))
			return
		}
		if errors.Is(err, compute.ErrInvalidInput) {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "block-commit") || strings.Contains(low, "permission denied") {
			jsonErr(w, http.StatusConflict, "cannot delete this snapshot: "+err.Error())
			return
		}
		h.vmActionErr(w, err, nil)
		return
	}
	h.audit.Log(auditFor(r, "vm.snapshot_delete", id, map[string]interface{}{
		"snap":            sid,
		"allocated_bytes": allocated,
	}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (h *Handler) RevertSnapshot(w http.ResponseWriter, r *http.Request) {
	if err := h.requirePermission(r, "snapshots"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	sid := chi.URLParam(r, "sid")
	unlock, err := h.lockSnapshotPolicy(id)
	if err != nil {
		h.vmActionErr(w, err, nil)
		return
	}
	defer unlock()
	// The route checked access before acquiring the lock. Ownership or
	// access labels may have changed while this request was waiting.
	if err := h.requireVMAccess(r, id); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	// The snapshot carries the metadata of its day. Protection and expiry
	// are decisions about the VM now, so they survive the revert.
	before, metaErr := h.compute.GetVMMeta(id)
	if metaErr != nil {
		h.vmActionErr(w, metaErr, nil)
		return
	}
	withoutWriteTimeout(w) // some pools copy the whole snapshot back
	if err := h.compute.RevertSnapshot(id, sid); err != nil {
		if isSnapshotNotFound(err) {
			jsonErr(w, http.StatusNotFound, "snapshot not found")
			return
		}
		if errors.Is(err, compute.ErrSnapshotAccessPolicy) {
			jsonErr(w, http.StatusConflict, err.Error())
			return
		}
		if isDiskOnlySnapshotRunningErr(err) {
			jsonErr(w, http.StatusConflict, "cannot revert a disk-only snapshot while the VM is running; shut it off first")
			return
		}
		if isDiskOnlySnapshotRevertErr(err) {
			jsonErr(w, http.StatusConflict, "this host's libvirt is too old to revert to a snapshot made while the VM was running; it needs libvirt 9.9 or later")
			return
		}
		h.vmActionErr(w, err, nil)
		return
	}
	if after, err := h.compute.GetVMMeta(id); err != nil || after.Protected != before.Protected || after.ExpiresAt != before.ExpiresAt {
		if _, err := h.compute.UpdateVMMeta(id, models.VMMetaUpdate{Protected: &before.Protected, ExpiresAt: &before.ExpiresAt}); err != nil {
			h.logError("snapshot_revert_meta_restore_failed", err, id)
		}
	}
	h.audit.Log(auditFor(r, "vm.snapshot_revert", id, map[string]interface{}{"snap": sid}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "reverted"})
}

func isSnapshotNotFound(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "domain snapshot not found")
}

func isDiskOnlySnapshotRunningErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "requires the vm to be shut off")
}

func isDiskOnlySnapshotRevertErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "disk-snapshot") ||
		strings.Contains(low, "refusing snapshot reversion") ||
		strings.Contains(low, "invalid target domain state")
}

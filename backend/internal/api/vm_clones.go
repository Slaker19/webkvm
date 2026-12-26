package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/audit"
	"webkvm/internal/compute"
	"webkvm/internal/models"
)

func (h *Handler) CloneVM(w http.ResponseWriter, r *http.Request) {
	if h.isRemote() {
		jsonErr(w, http.StatusNotImplemented, "KVM cloning must be run on the WebKVM server managing the source disks")
		return
	}
	id := chi.URLParam(r, "id")
	var req models.CloneVMRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if h.rejectDrainingPlacement(w, "") {
		return
	}
	if err := validateVMName(req.Name); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Report existing names before queuing the job. The KVM backend also
	// reserves the name while running the clone.
	if exists, derr := h.compute.DomainExists(req.Name); derr != nil {
		jsonErr(w, http.StatusServiceUnavailable, "cannot verify clone target: "+derr.Error())
		return
	} else if exists {
		jsonErr(w, http.StatusConflict, "a VM named "+req.Name+" already exists")
		return
	}
	src, serr := h.compute.GetDomain(id)
	if serr != nil {
		status := http.StatusServiceUnavailable
		if isNotFoundError(serr) {
			status = http.StatusNotFound
		}
		jsonErr(w, status, "cannot verify clone source: "+serr.Error())
		return
	}
	if src.State == models.VMStateRunning {
		jsonErr(w, http.StatusConflict, compute.ErrDomainMustBeStoppedToClone.Error())
		return
	}
	isContainer := isContainerVM(src)
	if isContainer && req.Linked {
		jsonErr(w, http.StatusBadRequest, "linked clones are only available for KVM VMs")
		return
	}
	if req.Linked && h.isHAOwned(r, id) { // the cluster would start it by itself
		h.vmActionErr(w, compute.ErrSourceAutostarts, nil)
		return
	}
	// The clone's disks must land in a pool that holds disks. A clone of
	// an Incus instance needs its own container pool.
	poolPurpose := compute.PoolPurposeDisk
	if isContainer {
		poolPurpose = compute.PoolPurposeContainer
	}
	if err := h.assertPoolPurpose(req.Pool, poolPurpose); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Quota: a clone is charged to whoever asks for it (an admin stays
	// exempt); charging the source owner let a user without quota clone
	// a shared VM and dodge their own limits. All checks stay synchronous
	// so a quota/ACL violation fails fast with 4xx; only the actual
	// (slow) clone runs in the background job.
	caller, role, _ := audit.FromRequest(r)
	owner := caller
	if role != models.RoleAdmin {
		diskGB := vmTotalDiskGB(src)
		if err := h.checkQuota(owner, 1, int64(src.VCPUs), src.RAMMB, diskGB); err != nil {
			jsonErr(w, http.StatusConflict, err.Error())
			return
		}
		clonePool := req.Pool
		if clonePool == "" {
			if isContainer {
				clonePool = vmRootPool(src)
				if clonePool == "" {
					jsonErr(w, http.StatusServiceUnavailable, "cannot resolve the Incus source root pool")
					return
				}
			} else {
				clonePool = h.defaultPool()
			}
		}
		if err := h.assertPoolPurpose(clonePool, poolPurpose); err != nil {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		// Source access does not grant the owner's placement permissions.
		u, uerr := h.userStore.Get(caller)
		if uerr != nil {
			jsonErr(w, http.StatusUnauthorized, "user not found")
			return
		}
		if err := assertPoolAllowed(u, clonePool); err != nil {
			jsonErr(w, http.StatusForbidden, err.Error())
			return
		}
		if req.Network != "" {
			if err := assertNetworkAllowed(u, req.Network); err != nil {
				jsonErr(w, http.StatusForbidden, err.Error())
				return
			}
		}
		if err := h.checkDiskQuota(owner, map[string]int64{clonePool: diskGB}); err != nil {
			jsonErr(w, http.StatusConflict, err.Error())
			return
		}
		req.Pool = clonePool
	}
	job := submitJob(jobOwner(r), "clone:"+req.Name, func() (any, error) {
		vm, err := h.compute.CloneDomain(id, req)
		if err != nil {
			return nil, err
		}
		// The clone copies the source's metadata wholesale; a copy of a
		// shared template must not come out shared with every user too.
		_, _ = h.compute.UpdateVMMeta(vm.ID, importedMetaUpdate(owner))
		h.audit.Log(auditFor(r, "vm.clone", id, map[string]interface{}{"new_id": vm.ID, "name": req.Name}))
		return vm, nil
	})
	jsonResp(w, http.StatusAccepted, map[string]string{"job": job.ID})
}

func vmRootPool(vm models.VM) string {
	for _, disk := range vm.Disks {
		if disk.Pool != "" && (disk.Target == "root" || disk.Target == "/") {
			return disk.Pool
		}
	}
	return ""
}

// BatchCloneVM initiates parallel or batch cloning of a source VM into N replicas.
func (h *Handler) BatchCloneVM(w http.ResponseWriter, r *http.Request) {
	if h.isRemote() {
		jsonErr(w, http.StatusNotImplemented, "KVM cloning must be run on the WebKVM server managing the source disks")
		return
	}
	id := chi.URLParam(r, "id")
	var req struct {
		BaseName string `json:"base_name"`
		Prefix   string `json:"prefix"`
		Count    int    `json:"count"`
		Pool     string `json:"pool"`
		Network  string `json:"network"`
		Linked   bool   `json:"linked"`
		Start    int    `json:"start"` // default: 1
		// Autostart starts every clone once created.
		Autostart bool `json:"autostart"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Autostart {
		if err := h.requirePermission(r, "control_power"); err != nil {
			jsonErr(w, http.StatusForbidden, err.Error())
			return
		}
	}
	if h.rejectDrainingPlacement(w, "") {
		return
	}
	if req.BaseName == "" && req.Prefix != "" {
		req.BaseName = req.Prefix
	}
	req.BaseName = strings.TrimSpace(req.BaseName)
	if req.BaseName == "" {
		jsonErr(w, http.StatusBadRequest, "base_name is required")
		return
	}
	if req.Count <= 0 || req.Count > 50 {
		jsonErr(w, http.StatusBadRequest, "count must be between 1 and 50")
		return
	}
	if req.Start <= 0 {
		req.Start = 1
	}

	src, serr := h.compute.GetDomain(id)
	if serr != nil {
		status := http.StatusServiceUnavailable
		if isNotFoundError(serr) {
			status = http.StatusNotFound
		}
		jsonErr(w, status, "cannot verify clone source: "+serr.Error())
		return
	}
	if src.State == models.VMStateRunning {
		jsonErr(w, http.StatusConflict, compute.ErrDomainMustBeStoppedToClone.Error())
		return
	}
	isContainer := isContainerVM(src)
	if isContainer && req.Linked {
		jsonErr(w, http.StatusBadRequest, "linked clones are only available for KVM VMs")
		return
	}
	if req.Linked && h.isHAOwned(r, id) { // the cluster would start it by itself
		h.vmActionErr(w, compute.ErrSourceAutostarts, nil)
		return
	}
	poolPurpose := compute.PoolPurposeDisk
	if isContainer {
		poolPurpose = compute.PoolPurposeContainer
	}
	if err := h.assertPoolPurpose(req.Pool, poolPurpose); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}

	owner, role, ip := audit.FromRequest(r)
	if role != models.RoleAdmin {
		u, uerr := h.userStore.Get(owner)
		if uerr != nil {
			jsonErr(w, http.StatusUnauthorized, "user not found")
			return
		}
		clonePool := req.Pool
		if clonePool == "" {
			if isContainer {
				clonePool = vmRootPool(src)
				if clonePool == "" {
					jsonErr(w, http.StatusServiceUnavailable, "cannot resolve the Incus source root pool")
					return
				}
			} else {
				clonePool = h.defaultPool()
			}
		}
		if err := assertPoolAllowed(u, clonePool); err != nil {
			jsonErr(w, http.StatusForbidden, err.Error())
			return
		}
		if req.Network != "" {
			if err := assertNetworkAllowed(u, req.Network); err != nil {
				jsonErr(w, http.StatusForbidden, err.Error())
				return
			}
		}
		if err := h.assertPoolPurpose(clonePool, poolPurpose); err != nil {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		req.Pool = clonePool

		diskGB := vmTotalDiskGB(src)
		totalDisk := diskGB * int64(req.Count)
		if err := h.checkQuota(owner, int64(req.Count), int64(src.VCPUs)*int64(req.Count), src.RAMMB*int64(req.Count), totalDisk); err != nil {
			jsonErr(w, http.StatusConflict, err.Error())
			return
		}
		if err := h.checkDiskQuota(owner, map[string]int64{clonePool: totalDisk}); err != nil {
			jsonErr(w, http.StatusConflict, err.Error())
			return
		}
	}

	// Check every generated name before queuing a potentially partial batch.
	for i := 0; i < req.Count; i++ {
		instanceName := fmt.Sprintf("%s-%02d", req.BaseName, req.Start+i)
		if err := validateVMName(instanceName); err != nil {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		exists, derr := h.compute.DomainExists(instanceName)
		if derr != nil {
			jsonErr(w, http.StatusServiceUnavailable, "cannot verify clone target: "+derr.Error())
			return
		}
		if exists {
			jsonErr(w, http.StatusConflict, "a VM named "+instanceName+" already exists")
			return
		}
	}

	jOwner := jobOwner(r)
	job := submitJob(jOwner, fmt.Sprintf("batch-clone:%s[%d]", req.BaseName, req.Count), func() (any, error) {
		var cloned []models.VM
		var stopped error // of the clones that were created but did not start
		for i := 0; i < req.Count; i++ {
			instanceName := fmt.Sprintf("%s-%02d", req.BaseName, req.Start+i)
			cloneReq := models.CloneVMRequest{
				Name:    instanceName,
				Pool:    req.Pool,
				Network: req.Network,
				Linked:  req.Linked,
			}
			vm, err := h.compute.CloneDomain(id, cloneReq)
			if err != nil {
				return cloned, fmt.Errorf("failed creating %s: %w", instanceName, err)
			}
			_, _ = h.compute.UpdateVMMeta(vm.ID, importedMetaUpdate(owner))
			cloned = append(cloned, vm)
			if req.Autostart {
				if err := h.workloadStarter.Start(vm.ID); err != nil {
					stopped = errors.Join(stopped, fmt.Errorf("%s was created but did not start: %w", instanceName, err))
				}
			}
		}
		h.audit.Log(audit.Entry{
			User:     owner,
			Role:     role,
			IP:       ip,
			Action:   "vm.batch_clone",
			Resource: id,
			Detail:   map[string]interface{}{"count": req.Count, "base_name": req.BaseName},
		})
		return cloned, stopped
	})

	jsonResp(w, http.StatusAccepted, map[string]string{"job": job.ID})
}

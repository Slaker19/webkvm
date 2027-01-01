package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/audit"
	"webkvm/internal/compute"
	"webkvm/internal/diskprobe"
	"webkvm/internal/libvirt"
	"webkvm/internal/models"
	"webkvm/internal/zvol"
)

// validDiskBuses is the same set the "Add Disk" dialog offers.
var validDiskBuses = map[string]bool{"virtio": true, "sata": true, "scsi": true, "ide": true}

// normalizeAttachDiskRequest defaults an omitted device to "disk" and
// rejects device/bus values libvirt would refuse. Without it a request
// with no device reached libvirt as an empty device (500) after the new
// volume had already been created.
func normalizeAttachDiskRequest(req *models.AttachDiskRequest) error {
	if req.ZVol != "" {
		if req.Source != "" {
			return errors.New("cannot specify both 'source' and 'zvol'")
		}
		if req.Device == "cdrom" {
			return errors.New("cannot attach ZFS volume as cdrom device")
		}
		req.Device = "disk"
	}
	if req.Device == "" {
		req.Device = "disk"
	}
	if req.Device != "disk" && req.Device != "cdrom" {
		return fmt.Errorf("invalid device %q (expected disk or cdrom)", req.Device)
	}
	// An empty bus is fine: AttachDisk picks virtio for disks and sata
	// for cdroms.
	if req.Bus != "" && !validDiskBuses[req.Bus] {
		return fmt.Errorf("invalid bus %q (expected virtio, sata, scsi or ide)", req.Bus)
	}
	if req.Path != "" {
		cleanPath, err := compute.ValidateContainerMountPath(req.Path)
		if err != nil {
			return err
		}
		req.Path = cleanPath
	}
	if req.Shift {
		if req.ZVol != "" {
			return errors.New("shift cannot be used with ZFS volumes")
		}
		if req.Pool != "" {
			return errors.New("shift cannot be used with storage pool volumes")
		}
		if req.Device == "cdrom" {
			return errors.New("shift cannot be used with cdrom devices")
		}
		if strings.TrimSpace(req.Source) == "" {
			return errors.New("shift requires a bind-mount source path")
		}
	}
	return nil
}

func (h *Handler) ListDisks(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	op, release, err := h.operatorFor(r.URL.Query().Get("node"))
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	defer release()
	vm, err := op.GetDomain(id)
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	jsonResp(w, http.StatusOK, vm.Disks)
}

func (h *Handler) CreateDisk(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req models.AttachDiskRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := normalizeAttachDiskRequest(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Scope = h.mediaScope(r)
	if h.isRemote() {
		// ZFS volumes and install media resolve against THIS host's
		// filesystem; only new blank disks and existing pool images are
		// served on a remote node.
		if req.ZVol != "" || req.Device == "cdrom" {
			h.remoteUnsupported(w, "zvol_and_media_attach_local_only")
			return
		}
		if req.Source != "" && !req.Force {
			jsonErrCode(w, http.StatusConflict, "remote_probe_unavailable",
				"existing disk images on a remote node cannot be inspected for data; pass force=true to attach it anyway")
			return
		}
	}
	if req.ZVol != "" {
		_, role, _ := audit.FromRequest(r)
		if role != models.RoleAdmin {
			jsonErr(w, http.StatusForbidden, "attaching ZFS volumes is restricted to administrators")
			return
		}
		cleanZVol := strings.TrimPrefix(strings.TrimSpace(req.ZVol), "/dev/zvol/")
		if err := zvol.ValidName(cleanZVol); err != nil {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		// ZVol collision guard: 409 if another VM is already using this zvol
		atts, err := h.compute.FindZVolAttachments(cleanZVol)
		if err != nil {
			jsonErr(w, http.StatusConflict, fmt.Sprintf("cannot check whether another VM uses ZFS volume %s: %v", cleanZVol, err))
			return
		}
		for _, a := range atts {
			if a.VMID != id {
				jsonErr(w, http.StatusConflict,
					fmt.Sprintf("ZFS volume %s is already attached to VM %q (%s)", cleanZVol, a.VMName, a.Target))
				return
			}
		}
		zinfo, zerr := zvol.Resolve(r.Context(), cleanZVol)
		if zerr != nil {
			jsonErr(w, http.StatusBadRequest, fmt.Sprintf("invalid ZFS volume %q: %v", cleanZVol, zerr))
			return
		}
		// Data inspection guard: 409 without force if zvol already holds data
		if !req.Force {
			if probe, perr := diskprobe.Basic(r.Context(), zinfo.Device); perr == nil && probe.HasData {
				detail := fmt.Sprintf("ZFS volume %s already contains data (format %s, %d bytes allocated)",
					cleanZVol, probe.Format, probe.Allocated)
				if probe.BackingFile != "" {
					detail += fmt.Sprintf(", backed by %s", filepath.Base(probe.BackingFile))
				}
				jsonErr(w, http.StatusConflict,
					detail+"; pass force=true to attach it anyway")
				return
			}
		}
	}
	if req.Source != "" {
		if req.Shift {
			_, role, _ := audit.FromRequest(r)
			if role != models.RoleAdmin {
				jsonErr(w, http.StatusForbidden, "container bind mounts with shift are restricted to administrators")
				return
			}
			if err := h.validateSharedFolderPath(req.Source); err != nil {
				jsonErr(w, http.StatusForbidden, err.Error())
				return
			}
		} else {
			source, err := h.resolveDiskSourceFile(req.Source)
			if errors.Is(err, compute.ErrPoolDown) {
				jsonErr(w, http.StatusServiceUnavailable, err.Error())
				return
			}
			if err != nil {
				jsonErr(w, http.StatusForbidden, err.Error())
				return
			}
			// Shared (unowned) ISO media is read-only and may be attached
			// to any VM. Everything else must be a volume the caller owns
			// or may use (F9): the pool ACL alone is not ownership.
			optical := func() bool { return req.Device == "cdrom" }
			req.Source = source
			req.SharedMediaOnly = optical() && h.sharedISOVolume(r, source)
			if !req.SharedMediaOnly {
				if optical() {
					if err := h.authorizeDiskSource(r, source, optical); err != nil {
						diskSourceAuthorizationError(w, err)
						return
					}
				} else if _, role, _ := audit.FromRequest(r); role != models.RoleAdmin {
					if !h.authorizeWritableDiskSource(w, r, source) {
						return
					}
				}
			}
			// A disk image may be attached to at most one VM at a time.
			// Sharing one image between two VMs means two independent write
			// streams into the same qcow2/raw file — silent, inescapable
			// data corruption. Refuse unless the only existing attachment is
			// this same VM (idempotent re-attach).
			if err := h.checkSourceNotAttachedElsewhere(id, req.Source, optical(), req.Force); err != nil {
				jsonErr(w, http.StatusConflict, err.Error())
				return
			}
			// Refuse to attach a disk image that already contains data unless
			// the operator explicitly forces it. A disk that already holds a
			// guest OS or another VM's data will not behave like a blank disk
			// — the resulting VM silently fails to boot, or its filesystem is
			// clobbered. Only .img/.qcow2 style images are inspected; ISOs
			// (cdrom) are never blocked.
			if req.Device == "disk" && !req.Force {
				if probe, perr := diskprobe.Basic(r.Context(), req.Source); perr == nil && probe.HasData {
					detail := fmt.Sprintf("disk image %s already contains data (format %s, %d bytes allocated)",
						filepath.Base(req.Source), probe.Format, probe.Allocated)
					if probe.BackingFile != "" {
						detail += fmt.Sprintf(", backed by %s", filepath.Base(probe.BackingFile))
					}
					jsonErr(w, http.StatusConflict,
						detail+"; pass force=true to attach it anyway")
					return
				}
			}
		}
	}
	// A brand new disk must be allocated in a pool that holds disks.
	// Only checked when a disk is actually created (SizeGB > 0): an
	// attachment of an existing file names its pool for bookkeeping
	// only, and a cdrom legitimately points into the ISO pool.
	if req.SizeGB > 0 && req.Device != "cdrom" {
		if err := h.assertPoolPurpose(req.Pool, compute.PoolPurposeDisk); err != nil {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	// Per-pool disk quota: a newly attached disk consumes space in its
	// pool (cdrom/ISO attachments don't allocate a disk image).
	if req.SizeGB > 0 {
		_, callerRole, _ := audit.FromRequest(r)
		owner := h.ownerOf(id)
		if owner == "" {
			if callerRole != models.RoleAdmin {
				jsonErr(w, http.StatusForbidden, "cannot verify pool ACL or quota for an unowned VM")
				return
			}
		} else {
			u, gerr := h.userStore.Get(owner)
			if gerr != nil {
				if callerRole != models.RoleAdmin {
					slog.Error("disk_create_quota_check_failed", "err", gerr, "vm", id, "owner", owner)
					jsonErr(w, http.StatusServiceUnavailable, "cannot verify quota: "+gerr.Error())
					return
				}
			} else if u.Role != models.RoleAdmin {
				pool := req.Pool
				if pool == "" {
					pool = h.defaultPool()
				}
				if err := assertPoolAllowed(u, pool); err != nil {
					jsonErr(w, http.StatusForbidden, err.Error())
					return
				}
				if err := h.checkDiskQuota(owner, map[string]int64{pool: req.SizeGB}); err != nil {
					jsonErr(w, http.StatusConflict, err.Error())
					return
				}
			}
		}
	}
	if err := h.compute.AttachDisk(id, req); err != nil {
		if errors.Is(err, compute.ErrNotImplemented) {
			jsonErr(w, http.StatusNotImplemented, err.Error())
			return
		}
		if errors.Is(err, compute.ErrInvalidInput) {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if strings.Contains(err.Error(), "resolve cdrom media") || strings.Contains(err.Error(), "media file") || strings.Contains(err.Error(), "ambiguous media") {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if code := diskConflictCode(err); code != "" {
			jsonErrCode(w, http.StatusConflict, code, err.Error())
			return
		}
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.audit.Log(auditFor(r, "vm.disk_attach", id, map[string]interface{}{"bus": req.Bus, "device": req.Device, "zvol": req.ZVol}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "attached"})
}

// authorizeWritableDiskSource binds the ownership checks to the exact
// volume the backend exposes for this pool and name. An ancestor pool does
// not own files in a subdirectory, and a registry entry alone does not prove
// which file a pool+name resolves to. The attachment collision stays in
// checkSourceNotAttachedElsewhere so this guard cannot diverge from it.
func (h *Handler) authorizeWritableDiskSource(w http.ResponseWriter, r *http.Request, path string) bool {
	pool, name, err := h.diskSourceVolume(path)
	if err != nil {
		jsonErr(w, http.StatusBadGateway, "could not verify disk ownership: "+err.Error())
		return false
	}
	if pool == "" || !h.poolVisibleTo(r, pool) {
		jsonErr(w, http.StatusForbidden, "source path is not a volume in a storage pool available to this user")
		return false
	}
	allowed, err := h.requireVolumeAccess(r, pool, name)
	if err != nil {
		jsonErr(w, http.StatusBadGateway, "could not verify disk ownership")
		return false
	}
	if !allowed {
		jsonErr(w, http.StatusForbidden, "access denied: this disk belongs to another user")
		return false
	}
	vol, err := h.compute.GetStorageVolume(pool, name)
	if errors.Is(err, compute.ErrNotImplemented) {
		return true // backend keeps no volume registry to compare against
	}
	if err != nil && !errors.Is(err, compute.ErrVolumeNotFound) {
		jsonErr(w, http.StatusBadGateway, "could not verify disk ownership")
		return false
	}
	volumePath := filepath.Clean(vol.Path)
	if real, rerr := h.evalSymlinks(volumePath); rerr == nil && !isBlockDevice(path) {
		volumePath = real
	}
	if err != nil || !filepath.IsAbs(vol.Path) || volumePath != path {
		jsonErr(w, http.StatusForbidden, "source path does not match a known storage volume")
		return false
	}
	return true
}

// ProbeDisk inspects a VM disk's underlying file, reporting its format,
// allocated/virtual size, whether it already contains recognizable
// data and, when libguestfs is installed and deep=1 is requested, which
// OS/partitions it holds. Read-only: this never modifies the disk.
func (h *Handler) ProbeDisk(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	dev := chi.URLParam(r, "dev")
	var path string
	if vm, err := h.compute.GetDomain(id); err == nil {
		for _, d := range vm.Disks {
			if d.Target == dev && d.Device != "cdrom" {
				path = d.Source
				break
			}
		}
	}
	if path == "" {
		jsonErr(w, http.StatusNotFound, "disk device not found")
		return
	}
	safePath, err := h.validateDiskSourcePath(path)
	if err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	path = safePath

	deep := r.URL.Query().Get("deep") == "1"
	if deep {
		// Deep inspection boots a libguestfs appliance and can take tens
		// of seconds; run it in a background job so the HTTP request does
		// not block, and let the caller poll the job like any other.
		inspector, ok := diskprobe.InspectorAvailable()
		job := submitJob(jobOwner(r), "disk-probe", func() (any, error) {
			cctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
			defer cancel()
			if !ok {
				return diskprobe.Deep(cctx, path, ""), nil
			}
			return diskprobe.Deep(cctx, path, inspector), nil
		})
		jsonResp(w, http.StatusAccepted, job)
		return
	}

	res, err := diskprobe.Basic(r.Context(), path)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonResp(w, http.StatusOK, res)
}

// writeDeviceError answers a failed change of a VM or one of its devices: what
// the request got wrong is a 4xx, and only the rest a 500.
func writeDeviceError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, compute.ErrNotImplemented):
		status = http.StatusNotImplemented
	case errors.Is(err, compute.ErrInvalidInput), errors.Is(err, compute.ErrNoPhysicalBridge):
		status = http.StatusBadRequest
	case isNotFoundError(err):
		status = http.StatusNotFound
	case errors.Is(err, compute.ErrConflict), errors.Is(err, compute.ErrDeviceAlreadyExists), errors.Is(err, compute.ErrDomainNotRunning):
		status = http.StatusConflict
	}
	jsonErr(w, status, err.Error())
}

func writeDetachError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, compute.ErrNotImplemented):
		jsonErr(w, http.StatusNotImplemented, err.Error())
	case isNotFoundError(err):
		jsonErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, compute.ErrCDROMNeedsShutdown):
		jsonErrCode(w, http.StatusConflict, "cdrom_needs_shutdown", err.Error())
	case errors.Is(err, compute.ErrDeviceStillAttached):
		jsonErrCode(w, http.StatusConflict, "device_still_attached", err.Error())
	default:
		writeDeviceError(w, err)
	}
}

func decodeConfirmDetach(r *http.Request) bool {
	var req struct {
		Confirm bool `json:"confirm"`
	}
	return decodeBody(r, &req) == nil && req.Confirm
}

const configOnlyDetachWarning = "the device was removed from persistent configuration only and may remain attached to the running VM until it is rebooted"
const configOnlyDetachAuditWarning = "persistent config only; live device may remain attached"

func (h *Handler) DeleteDisk(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	dev := chi.URLParam(r, "dev")
	if err := h.compute.DetachDisk(id, dev); err != nil {
		writeDetachError(w, err)
		return
	}
	h.audit.Log(auditFor(r, "vm.disk_detach", id, map[string]interface{}{"dev": dev}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "detached"})
}

func (h *Handler) DeleteDiskConfigOnly(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	dev := chi.URLParam(r, "dev")
	if !decodeConfirmDetach(r) {
		jsonErr(w, http.StatusBadRequest, "confirm=true is required to remove a device from persistent configuration only")
		return
	}
	if err := h.compute.DetachDiskConfigOnly(id, dev); err != nil {
		writeDetachError(w, err)
		return
	}
	h.audit.Log(auditFor(r, "vm.disk_detach_config_only", id, map[string]interface{}{
		"dev":     dev,
		"warning": configOnlyDetachAuditWarning,
	}))
	jsonResp(w, http.StatusOK, map[string]string{
		"status":  "detached_config_only",
		"warning": configOnlyDetachWarning,
	})
}

func (h *Handler) UpdateDisk(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	dev := chi.URLParam(r, "dev")
	var req struct {
		Source string `json:"source"`
		Force  bool   `json:"force,omitempty"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// Resolve symlinks and confine the source to known storage first: the
	// validated path is what the backend is told to use.
	source, err := h.resolveDiskSourceFile(req.Source)
	if err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	if isBlockDevice(source) {
		jsonErr(w, http.StatusBadRequest, "a block device cannot replace the content of a disk: attach it as a new one")
		return
	}
	// A shared (unowned) ISO may only replace media in an optical drive.
	// An unknown target is left to the backend, which refuses mediaOnly
	// unless the XML slot is a read-only CD-ROM.
	optical := func() bool {
		vm, err := h.compute.GetDomain(id)
		if err != nil {
			return false
		}
		for _, disk := range vm.Disks {
			if disk.Target == dev {
				return disk.Device == "cdrom"
			}
		}
		return true
	}
	isOptical := source != "" && optical()
	sharedMedia := isOptical && h.sharedISOVolume(r, source)
	if !sharedMedia {
		if err := h.authorizeDiskSource(r, source, func() bool { return isOptical }); err != nil {
			diskSourceAuthorizationError(w, err)
			return
		}
	}
	// Same attachment guard as CreateDisk: swapping a disk's source must
	// not let the caller grab an image that belongs to another VM. Volume
	// access is checked above, before this guard.
	if err := h.checkSourceNotAttachedElsewhere(id, source, isOptical, req.Force); err != nil {
		jsonErr(w, http.StatusConflict, err.Error())
		return
	}
	if err := h.compute.UpdateDiskSource(id, dev, source, sharedMedia); err != nil {
		if errors.Is(err, compute.ErrCDROMLocked) {
			jsonErrCode(w, http.StatusConflict, "cdrom_locked", err.Error())
			return
		}
		writeDeviceError(w, err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "updated"})
}

// sharedISOVolume reports whether source is an unowned .iso the caller may
// share between VMs: the only volume without an owner, and only readable as
// read-only optical media. The resolved name (not a caller-supplied one)
// decides, so a symlink to a disk is never treated as shared media.
func (h *Handler) sharedISOVolume(r *http.Request, source string) bool {
	if source == "" || !strings.EqualFold(filepath.Ext(source), ".iso") {
		return false
	}
	pool, name, ok := h.resolveVolumeFromSource(source)
	if !ok {
		if pool, ok = h.poolNameOfPath(source); !ok {
			return false
		}
		name = filepath.Base(source)
	}
	if !h.poolVisibleTo(r, pool) {
		return false
	}
	purpose, found := h.lookupPoolPurpose(pool)
	if !found || !compute.HasPurpose(purpose, compute.PoolPurposeISO) {
		return false
	}
	if h.volumeOwners != nil {
		if _, registered := h.volumeOwners.Get(pool, name); registered {
			return false
		}
	}
	return true
}

// ChangeDiskBus switches an existing disk/cdrom to a different bus.
// Bus can't be changed in place (it's baked into the device's target
// naming and address), so this detaches and reattaches the same
// source file on the new bus — see ChangeDiskBus in the libvirt
// package for the mechanics.
func (h *Handler) ChangeDiskBus(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	dev := chi.URLParam(r, "dev")
	var req struct {
		Bus string `json:"bus"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !validDiskBuses[req.Bus] {
		jsonErr(w, http.StatusBadRequest, "bus must be one of: virtio, sata, scsi, ide")
		return
	}
	vm, err := h.compute.GetDomain(id)
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	if vm.Hypervisor == "incus" {
		jsonErr(w, http.StatusBadRequest, "disk buses are not applicable to Incus")
		return
	}
	if vm.State != models.VMStateShutoff {
		jsonErr(w, http.StatusConflict, "shut down the VM before changing a disk bus")
		return
	}
	if err := h.compute.ChangeDiskBus(id, dev, req.Bus); err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.audit.Log(auditFor(r, "vm.disk_bus_change", id, map[string]interface{}{"dev": dev, "bus": req.Bus}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "updated"})
}

// resizeRemoteDisk resizes a disk of a remote node. A running domain grows
// online through libvirt (BlockResize). A stopped one is resized through the
// storage volume of its pool: the connector's qemu-img path would run on THIS
// host against a remote path.
func (h *Handler) resizeRemoteDisk(ctx context.Context, id, dev string, sizeGB int64) (int64, error) {
	vm, err := h.compute.GetDomain(id)
	if err != nil {
		return 0, err
	}
	if vm.State == models.VMStateRunning || vm.State == models.VMStatePaused {
		return h.compute.ResizeDomainDisk(ctx, id, dev, sizeGB)
	}
	for _, d := range vm.Disks {
		if d.Target != dev {
			continue
		}
		if d.Pool == "" || d.Source == "" || d.Type == "block" {
			return 0, errors.New("this disk is not a pool volume; its size cannot be changed from here")
		}
		if sizeGB < d.SizeGB {
			return 0, errors.New("shrinking a disk is not supported")
		}
		if err := h.compute.ResizeStorageVolume(d.Pool, filepath.Base(d.Source), sizeGB); err != nil {
			return 0, err
		}
		return sizeGB * 1024 * 1024 * 1024, nil
	}
	return 0, fmt.Errorf("disk %q not found on the instance", dev)
}

// ResizeDomainDisk grows the underlying file of a VM disk.
func (h *Handler) ResizeDomainDisk(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	dev := chi.URLParam(r, "dev")
	var req struct {
		SizeGB int64 `json:"size_gb"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.SizeGB <= 0 {
		jsonErr(w, http.StatusBadRequest, "size_gb must be positive")
		return
	}
	// Quota: growing a disk counts against its owner, against both the
	// global disk cap and this disk's pool cap. We use the resized
	// disk's actual current size/pool (not the VM's first-disk figure).
	_, callerRole, _ := audit.FromRequest(r)
	owner := h.ownerOf(id)
	if owner == "" {
		if callerRole != models.RoleAdmin {
			jsonErr(w, http.StatusForbidden, "cannot verify quota for an unowned VM")
			return
		}
	} else {
		u, gerr := h.userStore.Get(owner)
		if gerr != nil {
			if callerRole != models.RoleAdmin {
				slog.Error("disk_resize_quota_check_failed", "err", gerr, "vm", id, "owner", owner)
				jsonErr(w, http.StatusServiceUnavailable, "cannot verify quota: "+gerr.Error())
				return
			}
		} else if u.Role != models.RoleAdmin {
			cur, err := h.compute.GetDomain(id)
			if err != nil {
				// M-04: fail closed on growth — a failed lookup used to
				// skip the disk-cap check silently.
				slog.Error("disk_resize_quota_check_failed", "err", err, "vm", id)
				jsonErr(w, http.StatusServiceUnavailable, "cannot verify quota: "+err.Error())
				return
			}
			{
				pool := h.defaultPool()
				curSize := cur.DiskGB
				for _, d := range cur.Disks {
					if d.Target == dev {
						pool = d.Pool
						curSize = d.SizeGB
						break
					}
				}
				if req.SizeGB > curSize {
					delta := req.SizeGB - curSize
					if err := h.checkDiskQuota(owner, map[string]int64{pool: delta}); err != nil {
						jsonErr(w, http.StatusConflict, err.Error())
						return
					}
				}
			}
		}
	}
	var newBytes int64
	var err error
	if h.isRemote() {
		newBytes, err = h.resizeRemoteDisk(r.Context(), id, dev, req.SizeGB)
	} else {
		newBytes, err = h.compute.ResizeDomainDisk(r.Context(), id, dev, req.SizeGB)
	}
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.audit.Log(auditFor(r, "vm.disk_resize", id, map[string]interface{}{"dev": dev, "size_gb": req.SizeGB}))
	jsonResp(w, http.StatusOK, map[string]interface{}{
		"status":     "resized",
		"dev":        dev,
		"size_gb":    req.SizeGB,
		"size_bytes": newBytes,
	})
}

// Network interface handlers

func (h *Handler) ListNetIfaces(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	op, release, err := h.operatorFor(r.URL.Query().Get("node"))
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	defer release()
	vm, err := op.GetDomain(id)
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	jsonResp(w, http.StatusOK, vm.Networks)
}

func (h *Handler) CreateNetIface(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req models.AttachNetRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Network == "" {
		jsonErr(w, http.StatusBadRequest, "network is required")
		return
	}
	if req.VLANTag != nil && (*req.VLANTag < 1 || *req.VLANTag > 4094) {
		jsonErr(w, http.StatusBadRequest, "vlan_tag must be between 1 and 4094")
		return
	}
	if h.isRemote() && !libvirt.ValidRemoteBridgeName(req.Network) {
		jsonErrCode(w, http.StatusBadRequest, "invalid_bridge", "the bridge name must be 1-15 characters of letters, digits, '.', '_' or '-' (for example vmbr0)")
		return
	}
	if owner, role, _ := audit.FromRequest(r); role != models.RoleAdmin {
		u, uerr := h.userStore.Get(owner)
		if uerr != nil {
			jsonErr(w, http.StatusUnauthorized, "user not found")
			return
		}
		if err := assertNetworkAllowed(u, req.Network); err != nil {
			jsonErr(w, http.StatusForbidden, err.Error())
			return
		}
	}
	if err := h.compute.AttachNetworkIface(id, req); err != nil {
		writeDeviceError(w, err)
		return
	}
	h.audit.Log(auditFor(r, "vm.net_attach", id, map[string]interface{}{"network": req.Network}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "attached"})
}

func (h *Handler) DeleteNetIface(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	mac, err := url.PathUnescape(chi.URLParam(r, "mac"))
	if err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid mac encoding")
		return
	}
	if err := h.compute.DetachNetworkIface(id, mac); err != nil {
		writeDetachError(w, err)
		return
	}
	h.audit.Log(auditFor(r, "vm.net_detach", id, map[string]interface{}{"mac": mac}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "detached"})
}

func (h *Handler) DeleteNetIfaceConfigOnly(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	mac, err := url.PathUnescape(chi.URLParam(r, "mac"))
	if err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid mac encoding")
		return
	}
	if !decodeConfirmDetach(r) {
		jsonErr(w, http.StatusBadRequest, "confirm=true is required to remove a device from persistent configuration only")
		return
	}
	if err := h.compute.DetachNetworkIfaceConfigOnly(id, mac); err != nil {
		writeDetachError(w, err)
		return
	}
	h.audit.Log(auditFor(r, "vm.nic_detach_config_only", id, map[string]interface{}{
		"mac":     mac,
		"warning": configOnlyDetachAuditWarning,
	}))
	jsonResp(w, http.StatusOK, map[string]string{
		"status":  "detached_config_only",
		"warning": configOnlyDetachWarning,
	})
}

// Proxy device handlers (Incus instances)

func (h *Handler) ListProxyDevices(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	op, release, err := h.operatorFor(r.URL.Query().Get("node"))
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	defer release()
	vm, err := op.GetDomain(id)
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	proxies := vm.ProxyDevices
	if proxies == nil {
		proxies = []models.ProxyDevice{}
	}
	jsonResp(w, http.StatusOK, proxies)
}

func (h *Handler) CreateProxyDevice(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req models.AttachProxyRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := compute.ValidateAttachProxyRequest(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// The daemon creates the socket on the host, as root and in any folder.
	if _, role, _ := audit.FromRequest(r); role != models.RoleAdmin && strings.HasPrefix(req.Listen, "unix:") {
		jsonErr(w, http.StatusForbidden, "a unix socket on the host requires an administrator")
		return
	}
	if err := h.compute.AttachProxyDevice(id, req); err != nil {
		writeDeviceError(w, err)
		return
	}
	h.audit.Log(auditFor(r, "vm.proxy_attach", id, map[string]interface{}{
		"name":    req.Name,
		"listen":  req.Listen,
		"connect": req.Connect,
		"nat":     req.NAT,
	}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "attached"})
}

func (h *Handler) DeleteProxyDevice(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	name, err := url.PathUnescape(chi.URLParam(r, "name"))
	if err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid device name encoding")
		return
	}
	if strings.TrimSpace(name) == "" {
		jsonErr(w, http.StatusBadRequest, "proxy device name is required")
		return
	}
	if err := h.compute.DetachProxyDevice(id, name); err != nil {
		switch {
		case errors.Is(err, compute.ErrNotImplemented):
			jsonErr(w, http.StatusNotImplemented, err.Error())
		case errors.Is(err, compute.ErrInvalidInput):
			jsonErr(w, http.StatusBadRequest, err.Error())
		default:
			writeDetachError(w, err)
		}
		return
	}
	h.audit.Log(auditFor(r, "vm.proxy_detach", id, map[string]interface{}{"name": name}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "detached"})
}

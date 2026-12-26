package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/models"
	"webkvm/internal/safego"
)

const shutdownConfirmTimeout = 30 * time.Second

// humanizeStartError takes the raw libvirt error returned by
// StartDomain and turns it into something an operator can act on.
// The default virError(Code=..., Domain=..., Message=...) blob is
// technically complete but hostile to read, especially the "Cannot
// access storage file" case which is the most common failure mode
// after a fresh import (a CDROM ISO is missing on the destination).
func humanizeStartError(err error) string {
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(msg, "Cannot access storage file"):
		// Pull the path out of the libvirt error blob so we can
		// show a clean "ISO is missing" / "disk is missing" hint.
		if i := strings.Index(msg, "'/"); i >= 0 {
			if j := strings.Index(msg[i+1:], "'"); j >= 0 {
				path := msg[i+1 : i+1+j]
				_, statErr := os.Stat(path)
				if os.IsNotExist(statErr) {
					return fmt.Sprintf("Cannot start VM: storage file does not exist on this host: %s. Upload the ISO via the Storage page and attach it, or remove the disk/CDROM device from the VM configuration.", path)
				}
				return fmt.Sprintf("Cannot start VM: storage file is not readable: %s. Check file permissions and that the libvirt process can access it.", path)
			}
		}
		return "Cannot start VM: one of the configured storage files is missing or unreadable. Check the VM's disk and CDROM configuration."
	case strings.Contains(lower, "virtio-vga-gl"),
		(strings.Contains(lower, "opengl") || strings.Contains(lower, "egl")) &&
			(strings.Contains(lower, "not supported") || strings.Contains(lower, "disabled") || strings.Contains(lower, "failed to initialize")):
		return "Cannot start VM: this host's QEMU does not support 3D/OpenGL video (virtio-vga-gl). Disable 3D acceleration in Hardware & Settings (use standard virtio/vga/qxl) or install qemu-system-gui/EGL."
	case strings.Contains(lower, "spice graphics are not supported"),
		strings.Contains(lower, "spicevmc"),
		strings.Contains(lower, "spice") && (strings.Contains(lower, "not supported") || strings.Contains(lower, "unsupported")):
		return "Cannot start VM: this host's QEMU does not support SPICE graphics or spicevmc channels. Switch display to VNC only in Hardware & Settings or install SPICE/qemu-system-gui."
	case strings.Contains(lower, "cannot get interface mtu"),
		strings.Contains(lower, "bridge") && strings.Contains(lower, "does not exist"),
		strings.Contains(lower, "network not found"),
		strings.Contains(lower, "cannot find bridge"):
		return "Cannot start VM: a configured network bridge does not exist on this host. Create the bridge or update the VM's network interface."
	case strings.Contains(msg, "machine type"):
		return fmt.Sprintf("Cannot start VM: %s. The destination hypervisor does not support the machine type in the VM definition. Re-import the VM from a host with a compatible qemu version.", msg)
	case strings.Contains(msg, "Cannot find 'efi' firmware"),
		strings.Contains(lower, "unable to find any master var store"):
		return "Cannot start VM: OVMF/EFI firmware is not installed on this host. Install the ovmf package (e.g. apt install ovmf) and try again."
	case strings.Contains(lower, "swtpm") || (strings.Contains(lower, "tpm") && (strings.Contains(lower, "not found") || strings.Contains(lower, "failed") || strings.Contains(lower, "unavailable"))):
		return "Cannot start VM: TPM emulator (swtpm) is missing or failed on this host. Install swtpm or remove the TPM device."
	case strings.Contains(lower, "failed to get \"write\" lock"),
		strings.Contains(lower, "is another process using the image"),
		strings.Contains(lower, "permission denied"):
		return "Cannot start VM: cannot open or lock disk image (permission denied or already in use). Check file ownership (libvirt-qemu:libvirt-qemu) and ensure no other VM is using it."
	case strings.Contains(lower, "cannot allocate memory"),
		strings.Contains(lower, "not enough memory"),
		strings.Contains(lower, "insufficient memory"):
		return "Cannot start VM: not enough free RAM (or hugepages) on this host."
	case strings.Contains(lower, "node device not found"),
		strings.Contains(lower, "vfio"),
		strings.Contains(lower, "hostdev") && (strings.Contains(lower, "not found") || strings.Contains(lower, "in use")):
		return "Cannot start VM: a physical PCI/USB passthrough device is missing, unbound from VFIO, or already in use on this host."
	}
	return msg
}

// vmActionErr writes the right HTTP status for an instance operation:
// compute.ErrNotImplemented → 501 (the hypervisor backend does not
// support this operation, e.g. an LXD container before Fase 2), anything
// else → 500. Keeps containers from surfacing confusing internal errors.
// isNotFoundError recognizes a missing instance/pool/volume across the
// libvirt, Incus and filesystem layers.
func isNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, compute.ErrNotFound) || errors.Is(err, compute.ErrDeviceNotFound) {
		return true
	}
	s := strings.ToLower(err.Error())
	for _, needle := range []string{
		"domain not found", "no domain with matching", "instance not found",
		"storage pool not found", "no storage pool with matching",
		"volume not found", "no storage volume with matching",
		"no such file or directory",
	} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

// diskConflictCode names the conflicts over a VM, most of them over its disks,
// which the web explains in the language of the user.
func diskConflictCode(err error) string {
	switch {
	case errors.Is(err, compute.ErrDisksBusy):
		return "vm_disks_busy"
	case errors.Is(err, compute.ErrHasLinkedClones):
		return "vm_has_linked_clones"
	case errors.Is(err, compute.ErrSourceAutostarts):
		return "vm_autostarts"
	case errors.Is(err, compute.ErrHasSnapshotsToMove):
		return "vm_has_snapshots"
	case errors.Is(err, errVMBeingCreated):
		return "vm_being_created"
	case errors.Is(err, errVMExpired):
		return "vm_expired"
	case errors.Is(err, errVMIsTemplate):
		return "vm_is_template"
	}
	return ""
}

func (h *Handler) vmActionErr(w http.ResponseWriter, err error, humanize func(error) string) {
	if errors.Is(err, compute.ErrNotImplemented) {
		jsonErr(w, http.StatusNotImplemented, err.Error())
		return
	}
	if code := diskConflictCode(err); code != "" {
		jsonErrCode(w, http.StatusConflict, code, err.Error())
		return
	}
	var policyErr *startupPolicyError
	if errors.As(err, &policyErr) {
		jsonErr(w, http.StatusConflict, policyErr.Error())
		return
	}
	if isNotFoundError(err) {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	// State conflicts (start while running, force-off while stopped,
	// resume while not paused, ...) are a 409, not a 500.
	if errors.Is(err, compute.ErrDomainNotRunning) ||
		errors.Is(err, compute.ErrDomainNotPaused) ||
		errors.Is(err, compute.ErrDomainAlreadyPaused) ||
		errors.Is(err, compute.ErrStartInterrupted) ||
		errors.Is(err, compute.ErrDomainAlreadyRunning) {
		jsonErr(w, http.StatusConflict, err.Error())
		return
	}
	if humanize != nil {
		jsonErr(w, http.StatusInternalServerError, humanize(err))
		return
	}
	jsonErr(w, http.StatusInternalServerError, err.Error())
}

func (h *Handler) StartVM(w http.ResponseWriter, r *http.Request) {
	if err := h.requirePermission(r, "control_power"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	if h.rejectPacemakerManaged(w, r, id) {
		return
	}
	node := r.URL.Query().Get("node")
	op, release, err := h.operatorFor(node)
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	defer release()
	if !h.isRemote() && h.isLocalTarget(node) {
		err = h.workloadStarter.Start(id)
	} else {
		err = op.StartDomain(id)
	}
	if err != nil {
		h.vmActionErr(w, err, humanizeStartError)
		return
	}
	// Re-apply the firewall so port forwards for this VM take effect
	// once it boots and grabs its IP. Local only (a remote node owns its
	// own firewall). Best-effort: a failure here is logged, never fatal.
	if isLocalNode(node) && h.fwMgr != nil {
		if _, ferr := h.fwMgr.Apply(); ferr != nil {
			h.logError("firewall_reapply_after_start_failed", ferr, id)
		}
	}
	h.audit.Log(auditFor(r, "vm.start", id, nil))
	jsonResp(w, http.StatusOK, map[string]string{"status": "started"})
}

func (h *Handler) ShutdownVM(w http.ResponseWriter, r *http.Request) {
	h.shutdownVM(w, r, shutdownConfirmTimeout)
}

func (h *Handler) shutdownVM(w http.ResponseWriter, r *http.Request, timeout time.Duration) {
	if err := h.requirePermission(r, "control_power"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	if h.rejectPacemakerManaged(w, r, id) {
		return
	}
	op, release, err := h.operatorFor(r.URL.Query().Get("node"))
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	if err := op.ShutdownDomain(id); err != nil {
		h.vmActionErr(w, err, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	confirmed := h.pollShutdown(ctx, op, id, release)
	release = nil
	select {
	case stopped := <-confirmed:
		if stopped && ctx.Err() == nil {
			h.audit.Log(auditFor(r, "vm.shutdown", id, nil))
			jsonResp(w, http.StatusOK, map[string]string{"status": "shutdown"})
			return
		}
	case <-ctx.Done():
	}
	h.audit.Log(auditFor(r, "vm.shutdown", id, map[string]any{"confirmed": false}))
	jsonResp(w, http.StatusAccepted, map[string]any{"status": "shutdown_requested", "confirmed": false})
}

func (h *Handler) pollShutdown(ctx context.Context, op domainOperator, id string, release func()) <-chan bool {
	confirmed := make(chan bool, 1)
	// GetDomain cannot take a context. Keep the operator alive until any
	// in-flight read returns, even if the request has already stopped waiting.
	go func() {
		defer safego.Recover("vm_shutdown_confirmation")
		defer close(confirmed)
		defer release()
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for ctx.Err() == nil {
			vm, err := op.GetDomain(id)
			if err != nil {
				h.logError("vm_shutdown_state_read_failed", err, id)
				return
			}
			if vm.State == models.VMStateShutoff {
				confirmed <- true
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return confirmed
}

func (h *Handler) ForceOffVM(w http.ResponseWriter, r *http.Request) {
	if err := h.requirePermission(r, "control_power"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	if h.rejectPacemakerManaged(w, r, id) {
		return
	}
	op, release, err := h.operatorFor(r.URL.Query().Get("node"))
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	defer release()
	if err := op.ForceOffDomain(id); err != nil {
		if errors.Is(err, compute.ErrDomainNotRunning) {
			h.audit.Log(auditFor(r, "vm.forceoff", id, map[string]interface{}{"note": "already stopped"}))
			jsonResp(w, http.StatusOK, map[string]string{"status": "force off"})
			return
		}
		h.vmActionErr(w, err, nil)
		return
	}
	h.audit.Log(auditFor(r, "vm.forceoff", id, nil))
	jsonResp(w, http.StatusOK, map[string]string{"status": "force off"})
}

func (h *Handler) RebootVM(w http.ResponseWriter, r *http.Request) {
	if err := h.requirePermission(r, "control_power"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	if h.rejectPacemakerManaged(w, r, id) {
		return
	}
	node := r.URL.Query().Get("node")
	op, release, err := h.operatorFor(node)
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	defer release()
	if err := op.RebootDomain(id); err != nil {
		h.vmActionErr(w, err, nil)
		return
	}
	if isLocalNode(node) && h.fwMgr != nil {
		if _, ferr := h.fwMgr.Apply(); ferr != nil {
			h.logError("firewall_reapply_after_reboot_failed", ferr, id)
		}
	}
	h.audit.Log(auditFor(r, "vm.reboot", id, nil))
	jsonResp(w, http.StatusOK, map[string]string{"status": "reboot"})
}

func (h *Handler) SuspendVM(w http.ResponseWriter, r *http.Request) {
	if err := h.requirePermission(r, "control_power"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	if h.rejectPacemakerManaged(w, r, id) {
		return
	}
	op, release, err := h.operatorFor(r.URL.Query().Get("node"))
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	defer release()
	if err := op.SuspendDomain(id); err != nil {
		h.vmActionErr(w, err, nil)
		return
	}
	h.audit.Log(auditFor(r, "vm.suspend", id, nil))
	jsonResp(w, http.StatusOK, map[string]string{"status": "suspended"})
}

func (h *Handler) ResumeVM(w http.ResponseWriter, r *http.Request) {
	if err := h.requirePermission(r, "control_power"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	if h.rejectPacemakerManaged(w, r, id) {
		return
	}
	node := r.URL.Query().Get("node")
	op, release, err := h.operatorFor(node)
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	defer release()
	if !h.isRemote() && h.isLocalTarget(node) {
		err = h.workloadStarter.Resume(id)
	} else {
		err = op.ResumeDomain(id)
	}
	if err != nil {
		h.vmActionErr(w, err, nil)
		return
	}
	h.audit.Log(auditFor(r, "vm.resume", id, nil))
	jsonResp(w, http.StatusOK, map[string]string{"status": "resumed"})
}

func (h *Handler) GetBootDevice(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	device, err := h.compute.GetBootDevice(id)
	if err != nil {
		if errors.Is(err, compute.ErrNotImplemented) {
			jsonResp(w, http.StatusOK, map[string]string{"boot_device": ""})
			return
		}
		if isNotFoundError(err) {
			jsonErr(w, http.StatusNotFound, err.Error())
			return
		}
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"boot_device": device})
}

// GetVMLogs returns the trailing lines of the VM's hypervisor / guest log.
func (h *Handler) GetVMLogs(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	lines := 200
	if l := r.URL.Query().Get("lines"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			lines = n
		}
	}
	node := r.URL.Query().Get("node")
	if !isLocalNode(node) && !h.isLocalTarget(node) {
		h.remoteUnsupported(w, "hypervisor_logs_local_only")
		return
	}
	op, release, err := h.operatorFor(node)
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	defer release()
	logs, err := op.GetDomainLog(id, lines)
	if err != nil {
		h.vmActionErr(w, err, nil)
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"logs": logs})
}

func (h *Handler) SetBootDevice(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Device string `json:"device"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Device == "" {
		jsonErr(w, http.StatusBadRequest, "device is required")
		return
	}
	if req.Device != "disk" && req.Device != "hd" && req.Device != "cdrom" && req.Device != "network" {
		jsonErr(w, http.StatusBadRequest, "device must be one of: disk, hd, cdrom, network")
		return
	}
	if err := h.compute.SetBootDevice(id, req.Device); err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.audit.Log(auditFor(r, "vm.boot_set", id, map[string]interface{}{"device": req.Device}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "boot device updated"})
}

// GetAutostart returns the libvirtd autostart flag for a VM.
func (h *Handler) GetAutostart(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	enabled, err := h.compute.GetDomainAutostart(id)
	if err != nil {
		if isNotFoundError(err) {
			jsonErr(w, http.StatusNotFound, err.Error())
			return
		}
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonResp(w, http.StatusOK, map[string]bool{"autostart": enabled})
}

// SetAutostart toggles the libvirtd autostart flag for a VM.
func (h *Handler) SetAutostart(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := h.compute.SetDomainAutostart(id, req.Enabled); err != nil {
		h.vmActionErr(w, err, nil)
		return
	}
	h.audit.Log(auditFor(r, "vm.autostart_set", id, map[string]interface{}{"enabled": req.Enabled}))
	jsonResp(w, http.StatusOK, map[string]bool{"autostart": req.Enabled})
}

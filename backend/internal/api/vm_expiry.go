package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"webkvm/internal/compute"
	"webkvm/internal/configstore"
	"webkvm/internal/ha"
	"webkvm/internal/models"
	"webkvm/internal/safego"
)

const (
	vmExpiryInterval = time.Minute
	// vmExpiryNotice is how long before the expiry the warning goes out.
	vmExpiryNotice = 24 * time.Hour
	// vmExpiryGrace is what a guest gets to shut down before power is cut.
	vmExpiryGrace = 5 * time.Minute
	// maxVMExpiry catches milliseconds sent as seconds.
	maxVMExpiry = 10 * 365 * 24 * time.Hour
)

// rejectProtected answers 409 when the VM has deletion protection. It fails
// closed: an unreadable flag must not let a delete through.
func rejectProtected(w http.ResponseWriter, be interface {
	GetVMMeta(string) (models.VMMeta, error)
}, id string) bool {
	meta, err := be.GetVMMeta(id)
	if err != nil {
		if isNotFoundError(err) {
			jsonErr(w, http.StatusNotFound, err.Error())
		} else {
			jsonErr(w, http.StatusInternalServerError, "cannot check deletion protection: "+err.Error())
		}
		return true
	}
	if meta.Protected {
		jsonErrCode(w, http.StatusConflict, "vm_protected", "this VM is protected against deletion; turn the protection off first")
		return true
	}
	return false
}

// checkLifecycleMeta validates the protection and expiry part of a metadata
// update and writes the error itself.
func (h *Handler) checkLifecycleMeta(w http.ResponseWriter, r *http.Request, id string, upd models.VMMetaUpdate) bool {
	if upd.Protected != nil {
		if err := h.requirePermission(r, "delete_vm"); err != nil {
			jsonErr(w, http.StatusForbidden, err.Error())
			return false
		}
	}
	if upd.ExpiresAt == nil {
		return true
	}
	if err := h.requirePermission(r, "control_power"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return false
	}
	if *upd.ExpiresAt == 0 {
		return true
	}
	now := time.Now()
	if at := time.Unix(*upd.ExpiresAt, 0); !at.After(now) || at.After(now.Add(maxVMExpiry)) {
		jsonErrCode(w, http.StatusBadRequest, "invalid_expiry", "expires_at must be a future date in unix seconds, at most 10 years ahead")
		return false
	}
	// Only the WebKVM on the VM's own host enforces the date, and Pacemaker
	// would restart whatever it stops.
	if h.isRemote() {
		jsonErrCode(w, http.StatusConflict, "expiry_local_only", "set the expiry from the WebKVM of the node that runs this VM")
		return false
	}
	if h.isHAOwned(r, id) {
		jsonErrCode(w, http.StatusConflict, "expiry_ha_managed", "a VM managed by high availability cannot have an expiry date")
		return false
	}
	return true
}

// vmExpirySweeper shuts down expired VMs. The dates live in the VM metadata;
// this only remembers what it already did, so a restart at worst repeats a
// notice or restarts the grace period.
type vmExpirySweeper struct {
	list      func() ([]models.VM, error)
	shutdown  func(id string) error
	forceOff  func(id string) error
	haManaged func(models.VM) bool
	notify    func(level, subject, message string)
	hostname  string

	mu       sync.Mutex
	warned   map[string]int64     // VM ID -> expiry already announced
	stopping map[string]time.Time // VM ID -> when shutdown was requested
	forcing  map[string]bool
}

// RunVMExpiry enforces the expiry dates of the local instances until ctx ends.
func RunVMExpiry(ctx context.Context, be compute.Backend, settings *configstore.Store, record func(level, subject, message string)) {
	h := &Handler{compute: be, settings: settings} // for the HA lookups
	hostname, _ := os.Hostname()
	s := &vmExpirySweeper{
		list:      be.ListDomains,
		shutdown:  be.ShutdownDomain,
		forceOff:  be.ForceOffDomain,
		haManaged: func(vm models.VM) bool { return h.expiryLeftToHA(ctx, vm) },
		notify:    record,
		hostname:  hostname,
	}
	t := time.NewTicker(vmExpiryInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			func() {
				defer safego.Recover("vm_expiry_sweep")
				s.sweep(now)
			}()
		}
	}
}

// expiryLeftToHA reports whether Pacemaker owns the VM: it would restart
// whatever the sweeper stops.
func (h *Handler) expiryLeftToHA(ctx context.Context, vm models.VM) bool {
	if !h.clusterHAEnabled() {
		return false
	}
	kind := ha.KindKVM
	if vm.Hypervisor == ha.KindIncus {
		kind = ha.KindIncus
	}
	probe := probeHAOwnership(ctx, h.cpGroup())
	if len(probe.Fallback) > 0 {
		return true // the CIB is unreadable: leave every VM alone
	}
	_, ok, _ := probe.ownerOf(vm.Name, kind)
	return ok
}

func (s *vmExpirySweeper) sweep(now time.Time) {
	vms, err := s.list()
	if err != nil {
		slog.Warn("vm_expiry_list_failed", "err", err)
		return
	}
	s.mu.Lock()
	if s.warned == nil {
		s.warned, s.stopping, s.forcing = map[string]int64{}, map[string]time.Time{}, map[string]bool{}
	}
	s.mu.Unlock()

	for _, vm := range vms {
		if vm.ExpiresAt == 0 {
			s.forget(vm.ID)
			continue
		}
		expires := time.Unix(vm.ExpiresAt, 0)
		if now.Before(expires) {
			s.mu.Lock()
			delete(s.stopping, vm.ID)
			announce := expires.Sub(now) <= vmExpiryNotice && s.warned[vm.ID] != vm.ExpiresAt
			if announce {
				s.warned[vm.ID] = vm.ExpiresAt
			}
			s.mu.Unlock()
			// In an Incus cluster every member sees the instance: only its
			// own host announces it.
			if announce && s.isHere(vm) {
				s.notify("warning", "VM "+vm.Name+" expires soon",
					fmt.Sprintf("It will be shut down on %s. Extend or remove the expiry date to keep it running.", expires.UTC().Format("2006-01-02 15:04 MST")))
			}
			continue
		}
		if vm.State != models.VMStateRunning && vm.State != models.VMStatePaused {
			s.forget(vm.ID)
			continue
		}
		if s.haManaged(vm) {
			continue
		}
		s.stop(vm, now)
	}
}

// stop asks for a clean shutdown once and cuts power after the grace period.
// The calls run on their own goroutine: Incus waits for the guest.
func (s *vmExpirySweeper) stop(vm models.VM, now time.Time) {
	s.mu.Lock()
	since, asked := s.stopping[vm.ID]
	force := asked && now.Sub(since) >= vmExpiryGrace && !s.forcing[vm.ID]
	if !asked {
		s.stopping[vm.ID] = now
	}
	if force {
		s.forcing[vm.ID] = true
	}
	s.mu.Unlock()

	switch {
	case !asked:
		if s.isHere(vm) {
			s.notify("warning", "VM "+vm.Name+" expired", "Its expiry date has passed, so WebKVM is shutting it down. Its disks are kept.")
		}
		go func() {
			defer safego.Recover("vm_expiry_shutdown")
			if err := s.shutdown(vm.ID); err != nil {
				slog.Warn("vm_expiry_shutdown_failed", "vm", vm.Name, "err", err)
			}
		}()
	case force:
		slog.Warn("vm_expiry_force_off", "vm", vm.Name, "grace", vmExpiryGrace)
		go func() {
			defer safego.Recover("vm_expiry_force_off")
			err := s.forceOff(vm.ID)
			s.mu.Lock()
			delete(s.forcing, vm.ID) // retried on the next pass if it failed
			s.mu.Unlock()
			if err != nil {
				slog.Warn("vm_expiry_force_off_failed", "vm", vm.Name, "err", err)
			}
		}()
	}
}

func (s *vmExpirySweeper) isHere(vm models.VM) bool {
	return vm.Node == "" || vm.Node == "none" || vm.Node == s.hostname
}

func (s *vmExpirySweeper) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.warned, id)
	delete(s.stopping, id)
	delete(s.forcing, id)
}

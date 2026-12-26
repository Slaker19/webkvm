package api

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"webkvm/internal/models"
)

const (
	// vmListWait is how long the page waits for the hypervisor before it gets
	// the last list instead.
	vmListWait = 5 * time.Second
	// firstListWait is the same while there is no list yet.
	firstListWait = 30 * time.Second
)

var errListStalled = errors.New("the hypervisor does not answer; try again in a moment")

// vmListing keeps the last good list of instances for the interface. While a
// domain hangs inside libvirt, libvirt cannot list any of them; the page must
// stay usable meanwhile. Checks (quotas, disks in use) do not use this: they
// need the present state.
type vmListing struct {
	mu   sync.Mutex
	last []models.VM
	have bool
	slow bool // a call took too long and has not answered yet
}

// listVMs is ListDomains for what is only shown.
func (h *Handler) listVMs() ([]models.VM, error) {
	return h.vmList.get(h.compute.ListDomains, vmListWait)
}

func (l *vmListing) get(list func() ([]models.VM, error), wait time.Duration) ([]models.VM, error) {
	if l == nil {
		return list()
	}
	l.mu.Lock()
	if l.slow {
		defer l.mu.Unlock()
		return l.known()
	}
	if !l.have {
		wait = max(wait, firstListWait)
	}
	l.mu.Unlock()

	type answer struct {
		vms []models.VM
		err error
	}
	done := make(chan answer, 1)
	go func() {
		var a answer
		defer func() {
			if r := recover(); r != nil {
				slog.Error("vm_list_panic", "panic", r, "stack", string(debug.Stack()))
				a = answer{err: fmt.Errorf("internal error while listing instances")}
			}
			l.mu.Lock()
			l.slow = false
			if a.err == nil {
				l.last, l.have = slices.Clone(a.vms), true
			}
			done <- a // under the lock: get marks a call as slow only if it has not answered
			l.mu.Unlock()
		}()
		a.vms, a.err = list()
	}()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case a := <-done:
		return a.vms, a.err
	case <-t.C:
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case a := <-done: // it answered just now
		return a.vms, a.err
	default:
	}
	l.slow = true
	slog.Warn("vm_list_stalled")
	return l.known()
}

// known returns the last list. The caller holds the lock.
func (l *vmListing) known() ([]models.VM, error) {
	if !l.have {
		return nil, errListStalled
	}
	return slices.Clone(l.last), nil
}

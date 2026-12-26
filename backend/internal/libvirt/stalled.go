package libvirt

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"libvirt.org/go/libvirt"

	"webkvm/internal/models"
)

// A QEMU that stops answering (frozen, or waiting for storage that is gone)
// never completes the command it was sent. libvirt then makes every other
// query about that domain wait 30 seconds, and the connection only carries a
// handful of calls at a time: a few of them and WebKVM is blind to all VMs.

// stalledAfter is how long a monitor command can take before its domain is
// left alone. They normally take milliseconds.
const stalledAfter = time.Second

func stalled(info *libvirt.DomainControlInfo, err error) bool {
	return err == nil && info != nil && info.State == libvirt.DOMAIN_CONTROL_OCCUPIED &&
		time.Duration(info.StateTime)*time.Millisecond >= stalledAfter
}

// knownVM returns the last description of a domain whose QEMU does not
// answer. Asking libvirt for the control state never waits for QEMU.
func (c *Connector) knownVM(dom *libvirt.Domain, uuid string, state libvirt.DomainState) (models.VM, bool) {
	if state == libvirt.DOMAIN_SHUTOFF || !stalled(dom.GetControlInfo(0)) {
		return models.VM{}, false
	}
	v, ok := c.known.Load(uuid)
	if !ok {
		return models.VM{}, false
	}
	vm := v.(models.VM)
	vm.State = stateToVMState(state)
	slog.Warn("domain_not_answering", "vm", vm.Name, "id", uuid)
	return vm, true
}

func (c *Connector) remember(vm models.VM) {
	vm.Disks, vm.Networks = slices.Clone(vm.Disks), slices.Clone(vm.Networks)
	c.known.Store(vm.ID, vm)
}

// knownSize returns the size in GB that a disk had when its VM was last
// described.
func (c *Connector) knownSize(path string) (sizeGB int64) {
	c.known.Range(func(_, vm any) bool {
		for _, d := range vm.(models.VM).Disks {
			if d.Source == path {
				sizeGB = d.SizeGB
			}
		}
		return sizeGB == 0
	})
	return sizeGB
}

// forgetOthers drops what is known of the domains that no longer exist.
func (c *Connector) forgetOthers(vms []models.VM) {
	c.known.Range(func(id, _ any) bool {
		if !slices.ContainsFunc(vms, func(vm models.VM) bool { return vm.ID == id }) {
			c.known.Delete(id)
		}
		return true
	})
}

// activationError tells apart a refusal from a connection that broke while
// libvirt was still working on the request.
func activationError(err error) error {
	var le libvirt.Error
	if errors.As(err, &le) && le.Domain == libvirt.FROM_RPC {
		return fmt.Errorf("the connection to libvirt was lost before it answered, so the request may still complete: %w", err)
	}
	return err
}

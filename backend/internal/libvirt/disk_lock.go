package libvirt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"webkvm/internal/models"
	"webkvm/internal/safego"

	"libvirt.org/go/libvirt"
)

var (
	// ErrDisksBusy is returned when another operation has the disks of the VM.
	ErrDisksBusy = errors.New("the disks of the VM are being copied, moved or merged; try again when that ends")
	// ErrHasLinkedClones is returned when running a VM would change the
	// contents of the clones that share its disk.
	ErrHasLinkedClones = errors.New("other disks, such as those of linked clones, are built on the disk of this VM and running it would damage them; delete them first")
	// ErrSourceAutostarts is returned when a linked clone is asked of a VM
	// that would start by itself.
	ErrSourceAutostarts = errors.New("this VM starts by itself (autostart or cluster), which would damage its linked clones; turn that off first or make a full clone")
)

func (c *Connector) diskLock(uuid string) *sync.RWMutex {
	l, _ := c.disks.LoadOrStore(uuid, &sync.RWMutex{})
	return l.(*sync.RWMutex)
}

// busyError recognises that libvirt gave up waiting for another job on the VM,
// such as the copy of a backup.
func busyError(err error) error {
	var lerr libvirt.Error
	if errors.As(err, &lerr) && lerr.Code == libvirt.ERR_OPERATION_TIMEOUT {
		return fmt.Errorf("%w (%w)", ErrDisksBusy, err)
	}
	return err
}

// ShareDisks is for those that read the images of a VM. Until release, WebKVM
// does not merge, revert or move them; the VM may start, stop and write. It
// waits for whoever is changing them now.
func (c *Connector) ShareDisks(ctx context.Context, id string) (release func(), err error) {
	dom, err := c.lookupDomain(id)
	if err != nil {
		return nil, err
	}
	uuid, err := dom.GetUUIDString()
	if err == nil {
		err = c.disksAnswer(dom, false)
	}
	dom.Free()
	if err != nil {
		return nil, err
	}
	l := c.diskLock(uuid)
	for !l.TryRLock() {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w (%w)", ErrDisksBusy, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
	return l.RUnlock, nil
}

// CurrentVM returns a VM as it is now; ok is false if it no longer exists.
func (c *Connector) CurrentVM(id string) (vm models.VM, ok bool, err error) {
	vm, err = c.GetDomain(id)
	if errors.Is(err, ErrDomainNotFound) {
		return vm, false, nil
	}
	return vm, err == nil, err
}

// shareDisksBriefly is ShareDisks for whoever has a person waiting.
func (c *Connector) shareDisksBriefly(ctx context.Context, id string) (release func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return c.ShareDisks(ctx, id)
}

// ownDisks is for those that change or replace the images of a VM. It fails if
// somebody is reading them.
func (c *Connector) ownDisks(dom *libvirt.Domain) (release func(), err error) {
	uuid, err := dom.GetUUIDString()
	if err == nil {
		err = c.disksAnswer(dom, false)
	}
	if err != nil {
		return nil, err
	}
	l := c.diskLock(uuid)
	if !l.TryLock() {
		return nil, ErrDisksBusy
	}
	return l.Unlock, nil
}

// startWithDisks checks that the VM may write on its disks and keeps it so
// until release. A backup or an export does not stop it: they notice.
func (c *Connector) startWithDisks(dom *libvirt.Domain) (release func(), err error) {
	uuid, err := dom.GetUUIDString()
	if err == nil {
		err = c.disksAnswer(dom, true)
	}
	if err != nil {
		return nil, err
	}
	l := c.diskLock(uuid)
	if !l.TryRLock() {
		return nil, ErrDisksBusy
	}
	// Before the search: a linked clone made meanwhile looks at this.
	starts := c.startsOf(uuid)
	starts.Add(1)
	release = func() {
		starts.Add(-1)
		l.RUnlock()
	}
	if err := c.checkLinkedClones(dom, false); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// startsOf counts how many are starting the VM now.
func (c *Connector) startsOf(uuid string) *atomic.Int32 {
	n, _ := c.starts.LoadOrStore(uuid, &atomic.Int32{})
	return n.(*atomic.Int32)
}

// canBeBase returns an error if the VM may write on its disks: it runs, or
// somebody is starting it.
func (c *Connector) canBeBase(dom *libvirt.Domain) error {
	uuid, err := dom.GetUUIDString()
	if err != nil {
		return err
	}
	starting := c.startsOf(uuid).Load() > 0
	state, _, err := dom.GetState()
	if err != nil {
		return fmt.Errorf("check clone source state: %w", err)
	}
	if starting || state != libvirt.DOMAIN_SHUTOFF {
		return ErrDomainMustBeStoppedToClone
	}
	return nil
}

// linkedCloneScan bounds the search for linked clones when a VM starts. A pool
// that cannot be searched must not stop the VMs of the others.
const linkedCloneScan = 5 * time.Second

// checkLinkedClones refuses to let a VM write on a disk that others are built
// on: whatever it wrote would show up in them. If it cannot be known, only
// strict refuses.
func (c *Connector) checkLinkedClones(dom *libvirt.Domain, strict bool) error {
	xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		return err
	}
	var disks []string
	for _, d := range domainDisks(xmlDesc) {
		disks = append(disks, d.path)
	}
	return c.noClonesOn(disks, strict)
}

func (c *Connector) noClonesOn(disks []string, strict bool) (err error) {
	if len(disks) == 0 {
		return nil
	}
	type result struct {
		clones []string
		err    error
	}
	found := make(chan result, 1)
	go func() {
		defer safego.Recover("linked_clone_scan")
		clones, err := c.imagesOn(disks...)
		found <- result{clones, err}
	}()
	select {
	case r := <-found:
		if len(r.clones) > 0 {
			return linkedCloneError(r.clones)
		}
		err = r.err
	case <-time.After(linkedCloneScan):
		err = fmt.Errorf("%w: the storage pools did not answer in time", ErrBackingCheckUnavailable)
	}
	if err != nil && !strict {
		slog.Warn("linked_clones_unchecked", "err", err)
		err = nil
	}
	return err
}

func linkedCloneError(clones []string) error {
	for i := range clones {
		clones[i] = filepath.Base(clones[i])
	}
	return fmt.Errorf("%w: %s", ErrHasLinkedClones, strings.Join(clones, ", "))
}

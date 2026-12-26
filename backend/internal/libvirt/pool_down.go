package libvirt

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"libvirt.org/go/libvirt"

	"webkvm/internal/diskstate"
	"webkvm/internal/netfile"
	"webkvm/internal/safego"
)

// When the server of a pool is switched off, whoever asks for one of its files
// waits in the kernel until it is back. If that is libvirt, the pool stays locked
// meanwhile, and going through the pools takes the lock of each one. A few such
// questions and nobody can ask libvirt anything, about any pool or VM. So:
//
//   - nothing is asked about a pool whose folder does not answer (pool);
//   - the list of the pools and the sizes that lists show are waited for a
//     limited time, and then the last ones known are used;
//   - storage has a connection of its own: one only carries five calls at a time.

const (
	// poolWait is how long a server may take to answer before its pool is
	// given up.
	poolWait = 5 * time.Second
	// Keep time for the rest of the dashboard request when a NAS is offline.
	folderWait     = 1250 * time.Millisecond
	remotePoolWait = 30 * time.Second
	// knownPoolsWait is how long the list of the pools is waited for when there
	// is an earlier one.
	knownPoolsWait = 1500 * time.Millisecond
	// poolsFresh is how long the list of the pools is good for. The disks of
	// all VMs are looked up in it, one after the other.
	poolsFresh = time.Second
	// usageWait is how long the sizes of the volumes of a pool are waited for.
	usageWait = 10 * time.Second
	// removePoolWait is how long libvirt may take to stop and forget a pool.
	removePoolWait = 15 * time.Second
)

// PoolUnavailable is the state of an active pool whose files cannot be used
// now. Incus calls it the same.
const PoolUnavailable = "unavailable"

// ErrPoolDown is returned instead of using files whose server does not answer.
var ErrPoolDown = errors.New("storage does not answer")

// ErrStopNeedsStorage is returned, with ErrPoolDown, instead of stopping a VM
// whose disks are on a server that is off.
var ErrStopNeedsStorage = errors.New("the VM cannot be stopped now, because libvirt would wait for its storage and no other VM could be managed")

var (
	errNoConnection = errors.New("libvirt connection lost")
	errLibvirtWaits = errors.New("libvirt is waiting for it")
	errPoolStopping = errors.New("libvirt is still stopping it, and it will be removed when that ends")
)

func poolDown(where string, reason error) error {
	if reason == nil || errors.Is(reason, netfile.ErrNoAnswer) {
		return fmt.Errorf("%w: %s", ErrPoolDown, where)
	}
	return fmt.Errorf("%w: %s: %w", ErrPoolDown, where, reason)
}

// poolRef is a pool as libvirt has it, without looking at its files.
type poolRef struct {
	name, path, xml   string
	active, autostart bool
	info              libvirt.StoragePoolInfo
}

type poolList struct {
	at   time.Time // zero once something has changed
	refs []poolRef
}

func readPool(pool *libvirt.StoragePool) (ref poolRef, err error) {
	if ref.name, err = pool.GetName(); err != nil {
		return ref, err
	}
	if ref.xml, err = pool.GetXMLDesc(0); err != nil {
		return ref, err
	}
	info, err := pool.GetInfo()
	if err != nil {
		return ref, err
	}
	ref.info, ref.active = *info, info.State == libvirt.STORAGE_POOL_RUNNING
	ref.path = extractPoolPath(ref.xml)
	ref.autostart, _ = pool.GetAutostart()
	return ref, nil
}

// poolRefs returns the pools as they are now. If libvirt cannot say it, because
// one of them is blocked, they are as they were the last time.
func (c *Connector) poolRefs() ([]poolRef, error) {
	// Whoever asks after a change must not join a listing from before it.
	changes := c.poolChanges.Load()
	wait := c.patience()
	if c.lastPools.Load() != nil && !c.isRemote() {
		wait = knownPoolsWait
	}
	refs, err := c.askPools.Ask(strconv.FormatUint(changes, 10), wait, func() ([]poolRef, error) {
		started := time.Now()
		conn := c.storage()
		if conn == nil {
			return nil, errNoConnection
		}
		pools, err := conn.ListAllStoragePools(libvirt.CONNECT_LIST_STORAGE_POOLS_ACTIVE | libvirt.CONNECT_LIST_STORAGE_POOLS_INACTIVE)
		if err != nil {
			return nil, fmt.Errorf("list pools: %w", err)
		}
		refs := make([]poolRef, 0, len(pools))
		for i := range pools {
			if ref, err := readPool(&pools[i]); err == nil {
				refs = append(refs, ref)
			}
			_ = pools[i].Free()
		}
		if c.poolChanges.Load() != changes {
			started = time.Time{}
		}
		c.lastPools.Store(&poolList{started, refs})
		return refs, nil
	})
	if errors.Is(err, safego.ErrNoAnswer) {
		if last := c.lastPools.Load(); last != nil {
			return last.refs, nil
		}
		return nil, poolDown("a storage pool", errLibvirtWaits)
	}
	return refs, err
}

// recentPools is poolRefs for whoever asks many times in a row.
func (c *Connector) recentPools() ([]poolRef, error) {
	if last := c.lastPools.Load(); last != nil && time.Since(last.at) < poolsFresh {
		return last.refs, nil
	}
	return c.poolRefs()
}

// PoolFolders returns the folder of each pool, active or not, by name.
func (c *Connector) PoolFolders() (map[string]string, error) {
	refs, err := c.recentPools()
	folders := make(map[string]string, len(refs))
	for _, ref := range refs {
		folders[ref.name] = ref.path
	}
	return folders, err
}

// poolsChanged makes the next question about the pools go to libvirt.
func (c *Connector) poolsChanged() {
	c.poolChanges.Add(1)
	if last := c.lastPools.Load(); last != nil {
		c.lastPools.Store(&poolList{refs: last.refs})
	}
}

// poolsOf returns the pools whose folder has a file, the active ones first. The
// disks of several iSCSI or SCSI pools are in the same one.
func (c *Connector) poolsOf(path string) (found []poolRef) {
	refs, _ := c.recentPools()
	dir := filepath.Dir(filepath.Clean(path))
	for _, ref := range refs {
		if ref.path != "" && filepath.Clean(ref.path) == dir {
			found = append(found, ref)
		}
	}
	slices.SortStableFunc(found, func(a, b poolRef) int {
		switch {
		case a.active == b.active:
			return 0
		case a.active:
			return -1
		}
		return 1
	})
	return found
}

// pool finds a pool by name. It does not return one whose server is off.
func (c *Connector) pool(name string) (*libvirt.StoragePool, error) {
	if _, deleting := c.deleting.Load(name); deleting {
		return nil, poolDown("pool "+name, errPoolStopping)
	}
	ref, err := c.poolNow(name)
	if err != nil {
		return nil, err
	}
	if _, err := c.folder(ref); err != nil {
		return nil, err
	}
	conn := c.storage()
	if conn == nil {
		return nil, errNoConnection
	}
	return conn.LookupStoragePoolByName(name)
}

// poolNow reads a pool. It fails if libvirt is waiting for that one, but works
// when it is for another: then there is no list of the pools.
func (c *Connector) poolNow(name string) (poolRef, error) {
	if last := c.lastPools.Load(); last != nil && time.Since(last.at) < poolsFresh {
		for _, ref := range last.refs {
			if ref.name == name {
				return ref, nil
			}
		}
	}
	ref, err := c.askPool.Ask(name, c.patience(), func() (poolRef, error) {
		conn := c.storage()
		if conn == nil {
			return poolRef{}, errNoConnection
		}
		pool, err := conn.LookupStoragePoolByName(name)
		if err != nil {
			return poolRef{}, err
		}
		defer pool.Free()
		return readPool(pool)
	})
	if errors.Is(err, safego.ErrNoAnswer) {
		err = poolDown("pool "+name, errLibvirtWaits)
	}
	return ref, err
}

// refresh makes libvirt read the files of a pool again. If it cannot, it stops
// the pool, which then looks as if somebody had done it.
func (c *Connector) refresh(pool *libvirt.StoragePool) error {
	err := pool.Refresh(0)
	if err == nil || errors.Is(err, libvirt.ERR_OPERATION_INVALID) { // it was stopped already
		return err
	}
	if active, aerr := pool.IsActive(); aerr == nil && !active {
		if name, nerr := pool.GetName(); nerr == nil {
			c.stoppedPools.Store(name, true)
			c.poolsChanged()
			slog.Warn("pool_stopped_by_libvirt", "pool", name, "err", err)
		}
	}
	return err
}

// rescan is refresh for whoever only wants to see what others have added. An
// iSCSI pool is left as it is until all its disks work: stopping it closes the
// connection that the running VMs use.
func (c *Connector) rescan(pool *libvirt.StoragePool) error {
	desc, err := pool.GetXMLDesc(0)
	if err == nil && extractPoolType(desc) == "iscsi" {
		if active, err := pool.IsActive(); err != nil || active && (c.isRemote() || !lunsWork(pool)) {
			return err
		}
	}
	return c.refresh(pool)
}

// lunsWork reports whether the kernel can use all disks of an iSCSI pool.
func lunsWork(pool *libvirt.StoragePool) bool {
	vols, err := pool.ListAllStorageVolumes(0)
	if err != nil {
		return false
	}
	work := true
	for i := range vols {
		path, err := vols[i].GetPath()
		_ = vols[i].Free()
		work = work && err == nil && lunWorks(path)
	}
	return work
}

// lunWorks asks only the kernel: reading the disk could wait for the server.
func lunWorks(path string) bool {
	device, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	state, err := os.ReadFile(filepath.Join(sysBlock, filepath.Base(device), "device/state"))
	return err == nil && strings.TrimSpace(string(state)) == "running"
}

// patience is how long to wait for what libvirt knows about the pools. Another
// node may be far away.
func (c *Connector) patience() time.Duration {
	if c.isRemote() {
		return remotePoolWait
	}
	return poolWait
}

// folder returns the device that has the folder of a pool, if it is on this
// host, or an error if its files cannot be used now.
func (c *Connector) folder(ref poolRef) (device uint64, err error) {
	if _, deleting := c.deleting.Load(ref.name); deleting {
		return 0, poolDown(ref.where(), errPoolStopping)
	}
	if !filepath.IsAbs(ref.path) || c.isRemote() {
		return 0, nil
	}
	i, err := statPath(ref.path, folderWait)
	if !netfile.Answered(err) {
		return 0, poolDown(ref.where(), err)
	}
	if ref.active && !i.Network() && ref.isShare() {
		// In a container only libvirt, outside, may have the share. Otherwise
		// anything written now would end up under it.
		host, err := statPath(hostRoot+ref.path, folderWait)
		if !netfile.Answered(err) {
			return 0, poolDown(ref.where(), err)
		}
		if err != nil || !host.Network() {
			return 0, poolDown(ref.where(), errNotMounted)
		}
	}
	if ref.active && extractPoolType(ref.xml) == "iscsi" {
		// Its folder is in memory: only the server can say it.
		if err := lunServerAnswers(extractSourceHost(ref.xml), strconv.Itoa(cmp.Or(extractSourcePort(ref.xml), iscsiPort))); err != nil {
			return 0, err
		}
	}
	return i.Device, nil
}

// shareMounted returns an error if the pool is a share that is not started: what
// its folder has now is on the disk of the host, under the place of the share.
func (c *Connector) shareMounted(ref poolRef) error {
	if ref.active || !ref.isShare() {
		return nil
	}
	return poolDown(ref.where(), errNotMounted)
}

const iscsiPort = 3260

// askServers shares the answer of an iSCSI server: a page asks for several of
// its disks at once.
var askServers safego.Group[struct{}]

// lunServerAnswers returns an error if the server of an iSCSI disk cannot be
// reached now. Whoever read the disk would wait for minutes.
func lunServerAnswers(host, port string) error {
	_, err := askServers.Ask(net.JoinHostPort(host, port), folderWait, func() (struct{}, error) {
		return struct{}{}, serverAnswers(context.Background(), "iscsi", host, port)
	})
	if errors.Is(err, safego.ErrNoAnswer) {
		return poolDown(host, nil)
	}
	return err
}

// lunServer returns the server of an iSCSI disk, given by the name that udev
// makes: /dev/disk/by-path/ip-HOST:PORT-iscsi-IQN-lun-N.
func lunServer(path string) (host, port string, ok bool) {
	name, ok := strings.CutPrefix(path, "/dev/disk/by-path/ip-")
	if !ok {
		return "", "", false
	}
	server, _, ok := strings.Cut(name, "-iscsi-")
	colon := strings.LastIndexByte(server, ':') // IPv6 comes without brackets
	if !ok || colon < 0 {
		return "", "", false
	}
	return server[:colon], server[colon+1:], true
}

// hostRoot is the root of the host as seen from a container that shares its
// processes. Elsewhere it is the root of WebKVM.
const hostRoot = "/proc/1/root"

var errNotMounted = errors.New("nothing is mounted there")

func (ref poolRef) where() string {
	if ref.path == "" {
		return "pool " + ref.name
	}
	return fmt.Sprintf("pool %s (%s)", ref.name, ref.path)
}

// isShare reports whether a pool only exists while something is mounted: libvirt
// mounts those of type netfs, and WebKVM the SMB ones with a password.
func (ref poolRef) isShare() bool {
	switch extractPoolType(ref.xml) {
	case "netfs":
		return true
	case "dir":
		_, own := ownSMBUnit(ref.path)
		return own
	}
	return false
}

// The tests replace these.
var (
	statPath   = netfile.Stat
	hostMounts = diskstate.New()
	sysBlock   = "/sys/block"
	dialServer = (&net.Dialer{Timeout: poolWait}).DialContext
)

// serverAnswers returns an error if a storage server does not take connections.
// One that refuses them does answer: using it tells then why. An empty port is
// the usual one of the format.
func serverAnswers(ctx context.Context, format, host, port string) error {
	if port == "" {
		switch format {
		case "", "auto", "nfs":
			port = "2049"
		case "cifs":
			port = "445"
		case "iscsi":
			port = "3260"
		default:
			return nil
		}
	}
	conn, err := dialServer(ctx, "tcp", net.JoinHostPort(host, port))
	if err == nil {
		_ = conn.Close()
	} else if !errors.Is(err, syscall.ECONNREFUSED) {
		return poolDown(host, err)
	}
	return nil
}

// filesAnswer returns an error if the server of any of these files is off.
func (c *Connector) filesAnswer(paths ...string) error {
	if c.isRemote() {
		return nil // they are not on this host
	}
	return filesAnswer(paths...)
}

func filesAnswer(paths ...string) error {
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			continue
		}
		if host, port, ok := lunServer(path); ok {
			if err := lunServerAnswers(host, port); err != nil {
				return err
			}
			continue
		}
		// The folder first: many files of a server that is off are only one
		// question. The file may be a link to somewhere else.
		for _, p := range []string{filepath.Dir(path), path} {
			if _, err := statPath(p, poolWait); !netfile.Answered(err) {
				return poolDown(path, err)
			}
		}
	}
	return nil
}

// disksAnswer returns an error if whoever opened the disks of a VM now would
// wait for a server that is off. libvirt would do it with the VM locked, and
// then not even the list of the VMs works. To start a VM everything it uses
// has to answer: ISOs and shared folders too.
func (c *Connector) disksAnswer(dom *libvirt.Domain, toStart bool) error {
	if c.isRemote() {
		return nil
	}
	desc, err := dom.GetXMLDesc(0)
	if err != nil {
		return err
	}
	files, ends, err := c.domainFiles(desc, toStart)
	if err != nil {
		return err
	}
	if err := filesAnswer(files...); err != nil {
		return err
	}
	return c.imagesAnswer(ends...)
}

// canStop returns an error if stopping a VM would block libvirt. When QEMU ends,
// libvirt gives the disks back to root: with their server off it waits for it
// with the VM locked, and then not even the list of the VMs works.
func (c *Connector) canStop(dom *libvirt.Domain) error {
	if c.isRemote() {
		return nil
	}
	desc, err := dom.GetXMLDesc(0)
	if err != nil {
		return err
	}
	files, _, err := c.domainFiles(desc, false)
	if err != nil {
		return nil // whatever it is, it is not a reason to leave the VM on
	}
	files = slices.DeleteFunc(files, func(file string) bool {
		_, _, lun := lunServer(file) // their files are in the memory of the host
		return lun
	})
	if err := filesAnswer(files...); errors.Is(err, ErrPoolDown) {
		return fmt.Errorf("%w: %w", ErrStopNeedsStorage, err)
	}
	return nil
}

// sourceAnswers is disksAnswer for a file that a VM is about to use.
func (c *Connector) sourceAnswers(path string, qcow2 bool) error {
	if qcow2 {
		return c.imagesAnswer(path)
	}
	return c.filesAnswer(path)
}

// imagesAnswer is filesAnswer for qcow2 images and those they are built on.
func (c *Connector) imagesAnswer(images ...string) error {
	if c.isRemote() {
		return nil
	}
	for _, image := range images {
		// The limit is for images that name each other.
		for i := 0; i < 100 && image != ""; i++ {
			err := filesAnswer(image)
			if err == nil {
				image, err = backingFileOf(image)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// domainFiles returns the images of the disks of a VM, those they are built on
// and, if all, its ISOs and shared folders. A VM that is off does not say what
// its images are built on: those that have to be read to know are also in ends.
func (c *Connector) domainFiles(desc string, all bool) (files, ends []string, err error) {
	var dom struct {
		Disks []struct {
			diskBackingStore
			Device string `xml:"device,attr"`
			Driver struct {
				Type string `xml:"type,attr"`
			} `xml:"driver"`
		} `xml:"devices>disk"`
		Shares []struct {
			Source struct {
				Dir string `xml:"dir,attr"`
			} `xml:"source"`
		} `xml:"devices>filesystem"`
	}
	if err := xml.Unmarshal([]byte(desc), &dom); err != nil {
		return nil, nil, fmt.Errorf("parse domain: %w", err)
	}
	for _, d := range dom.Disks {
		if !all && (d.Device == "cdrom" || d.Device == "floppy") {
			continue
		}
		if d.Source.Pool != "" {
			ref, err := c.poolNamed(d.Source.Pool)
			if err != nil {
				return nil, nil, err
			}
			d.Source.File = filepath.Join(ref.path, d.Source.Volume)
		}
		for image := &d.diskBackingStore; image != nil; image = image.Backing {
			file := cmp.Or(image.Source.File, image.Source.Device)
			if file == "" {
				break
			}
			files = append(files, file)
			// What a raw disk holds is up to the VM.
			if image.Backing == nil && d.Driver.Type == "qcow2" {
				ends = append(ends, file)
			}
		}
	}
	if all {
		for _, s := range dom.Shares {
			files = append(files, s.Source.Dir)
		}
	}
	return files, ends, nil
}

// poolNamed returns a pool as it is known, whether or not it answers.
func (c *Connector) poolNamed(name string) (poolRef, error) {
	refs, _ := c.recentPools()
	for _, ref := range refs {
		if ref.name == name {
			return ref, nil
		}
	}
	ref, err := c.poolNow(name)
	if isNoPool(err) {
		err = fmt.Errorf("storage pool not found: %s", name)
	}
	return ref, err
}

func isNoPool(err error) bool {
	var lerr libvirt.Error
	return errors.As(err, &lerr) && lerr.Code == libvirt.ERR_NO_STORAGE_POOL
}

// neverDisks reports whether somebody said that a pool is only for things that no
// disk can be built on.
func (c *Connector) neverDisks(name string) bool {
	if c.purposes == nil {
		return false
	}
	purpose := c.purposes.Get(name)
	return purpose != "" && !slices.ContainsFunc(strings.Split(purpose, ","), func(p string) bool {
		p = strings.TrimSpace(p)
		return p != PoolPurposeISO && p != PoolPurposeBackup
	})
}

// poolDirs returns the folders of the pools. The error says which ones with disks
// cannot be looked into now: they are not among the folders.
func (c *Connector) poolDirs() (dirs []string, err error) {
	refs, err := c.poolRefs()
	if err != nil {
		return nil, err
	}
	var down []string
	for _, ref := range refs {
		if !filepath.IsAbs(ref.path) {
			continue
		}
		if _, err := c.folder(ref); err == nil && c.shareMounted(ref) == nil {
			dirs = append(dirs, ref.path)
		} else if !c.neverDisks(ref.name) {
			down = append(down, ref.name)
		}
	}
	if len(down) > 0 {
		err = poolDown("pool "+strings.Join(down, ", "), nil)
	}
	return dirs, err
}

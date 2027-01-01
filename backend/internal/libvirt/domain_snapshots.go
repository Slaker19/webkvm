package libvirt

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"webkvm/internal/backupstore"
	"webkvm/internal/models"
	"webkvm/internal/sysutil"

	"libvirt.org/go/libvirt"
)

// ErrMemorySnapshotRequiresRunning is returned when a memory snapshot
// is requested for a VM that is not running.
var ErrMemorySnapshotRequiresRunning = errors.New("a memory snapshot requires the VM to be running")

// ExportSnapshots returns the snapshots and disk layers that a backup archive
// of the domain needs besides the active disks.
func (c *Connector) ExportSnapshots(domainID string) (backupstore.SnapshotSet, error) {
	if err := c.ensureConnected(); err != nil {
		return backupstore.SnapshotSet{}, err
	}
	dom, err := c.lookupDomain(domainID)
	if err != nil {
		return backupstore.SnapshotSet{}, err
	}
	defer dom.Free()

	xmlDesc, err := dom.GetXMLDesc(0)
	if err != nil {
		return backupstore.SnapshotSet{}, fmt.Errorf("domain XML: %w", err)
	}
	disks, err := c.diskChains(dom, xmlDesc)
	if err != nil {
		return backupstore.SnapshotSet{}, err
	}
	// Parents first: restoring needs that order.
	list, err := dom.ListAllSnapshots(libvirt.DOMAIN_SNAPSHOT_LIST_TOPOLOGICAL)
	if err != nil {
		return backupstore.SnapshotSet{}, fmt.Errorf("list snapshots: %w", err)
	}
	var snaps []snapshotDef
	for i := range list {
		desc, xerr := list[i].GetXMLDesc(0)
		list[i].Free()
		if xerr != nil {
			err = errors.Join(err, xerr)
			continue
		}
		def, perr := parseSnapshotDef(desc)
		err = errors.Join(err, perr)
		snaps = append(snaps, def)
	}
	if err != nil {
		return backupstore.SnapshotSet{}, fmt.Errorf("read snapshots: %w", err)
	}
	set := planSnapshots(disks, snaps)
	set.Images = chainImages(disks)
	return set, nil
}

func (c *Connector) SnapshotDiskVolumes(domainID string) ([]models.DiskVolumeRef, error) {
	dom, err := c.lookupDomain(domainID)
	if err != nil {
		return nil, err
	}
	defer dom.Free()
	name, err := dom.GetName()
	if err != nil {
		return nil, err
	}
	pool := c.diskPoolOfDomain(dom)
	snaps, err := dom.ListAllSnapshots(0)
	if err != nil {
		return nil, err
	}
	defer func() {
		for i := range snaps {
			snaps[i].Free()
		}
	}()
	var refs []models.DiskVolumeRef
	for i := range snaps {
		snapName, err := snaps[i].GetName()
		if err != nil {
			return nil, err
		}
		vol, err := c.lookupSnapshotVolume(pool, name+"."+snapName)
		// shortcut: internal snapshots have no separate volume; revisit if libvirt exposes one differently.
		if errors.Is(err, ErrVolumeNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		refs = append(refs, models.DiskVolumeRef{Pool: pool, Name: vol.Name, Source: vol.Path, Snapshot: true})
	}
	if c.isRemote() {
		slog.Warn("snapshot_backing_enumeration_skipped_remote", "vm", name)
		return refs, nil
	}
	xmlDesc, err := dom.GetXMLDesc(0)
	if err != nil {
		slog.Warn("snapshot_backing_xml_failed", "vm", name, "err", err)
		return refs, nil
	}
	qcow2 := map[string]bool{}
	for _, d := range domainDisks(xmlDesc) {
		qcow2[d.path] = d.format == "qcow2"
	}
	for _, disk := range c.parseDisksFiltered(xmlDesc, true) {
		if !qcow2[disk.Source] {
			continue
		}
		if disk.Device != "disk" || disk.Source == "" || disk.Pool == "" {
			continue
		}
		poolPath, err := c.GetPoolPath(disk.Pool)
		if err != nil {
			slog.Warn("snapshot_backing_pool_failed", "vm", name, "pool", disk.Pool, "err", err)
			continue
		}
		chain, err := snapshotBackingChain(name, disk.Pool, poolPath, disk.Source)
		if err != nil {
			slog.Warn("snapshot_backing_enumeration_failed", "vm", name, "disk", disk.Source, "err", err)
			continue
		}
		refs = append(refs, chain...)
	}
	return refs, nil
}

func snapshotBackingChain(vmName, pool, poolPath, active string) ([]models.DiskVolumeRef, error) {
	out, err := sysutil.DefaultRunner.RunWithTimeout("qemu-img", 5*time.Second,
		"info", "-U", "-f", "qcow2", "--backing-chain", "--output=json", "--", active)
	if err != nil {
		return nil, fmt.Errorf("qemu-img backing chain: %w", err)
	}
	return snapshotBackingRefs(out, vmName, pool, poolPath, active)
}

func snapshotBackingRefs(data []byte, vmName, pool, poolPath, active string) ([]models.DiskVolumeRef, error) {
	var chain []struct {
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(data, &chain); err != nil {
		return nil, fmt.Errorf("parse backing chain: %w", err)
	}
	if len(chain) == 0 {
		return nil, nil
	}
	poolPath = filepath.Clean(poolPath)
	active = filepath.Clean(active)
	if vmName == "" || pool == "" || !filepath.IsAbs(poolPath) || !filepath.IsAbs(active) ||
		filepath.Clean(chain[0].Filename) != active {
		return nil, errors.New("invalid backing chain root or pool")
	}
	realPool, err := filepath.EvalSymlinks(poolPath)
	if err != nil {
		return nil, fmt.Errorf("resolve backing pool: %w", err)
	}
	var refs []models.DiskVolumeRef
	seen := map[string]bool{active: true}
	for _, layer := range chain[1:] {
		path := filepath.Clean(layer.Filename)
		base := filepath.Base(path)
		if !filepath.IsAbs(path) || filepath.Dir(path) != poolPath || seen[path] ||
			!strings.HasPrefix(base, vmName+".") || strings.EqualFold(filepath.Ext(base), ".iso") {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		realPath, err := filepath.EvalSymlinks(path)
		if err != nil || filepath.Dir(realPath) != realPool {
			continue
		}
		seen[path] = true
		refs = append(refs, models.DiskVolumeRef{Pool: pool, Name: base, Source: path, Snapshot: true})
	}
	return refs, nil
}

func (c *Connector) ListSnapshots(domainID string) ([]models.Snapshot, error) {
	dom, err := c.lookupDomain(domainID)
	if err != nil {
		return nil, err
	}
	defer dom.Free()

	// For each snapshot, we look up "<vmname>.<snapname>" in the disk
	// pool to read the libvirt `Allocated` (= data size when the
	// snapshot was created). The domain name is needed to build the
	// volume key; get it once up front so the per-snapshot lookup is
	// a single libvirt call.
	domainName, _ := dom.GetName()
	poolName := c.diskPoolOfDomain(dom)

	// Refresh the pool so freshly created snapshot overlays are visible
	// to lookupSnapshotVolume. Best-effort.
	_ = c.RefreshPool(poolName)

	snaps, err := dom.ListAllSnapshots(0)
	if err != nil {
		return nil, fmt.Errorf("list snapshots: %w", err)
	}

	currentSnap, _ := dom.SnapshotCurrent(0)

	result := make([]models.Snapshot, 0, len(snaps))
	for i := range snaps {
		name, _ := snaps[i].GetName()
		xmlDesc, _ := snaps[i].GetXMLDesc(0)
		created := extractSnapshotCreation(xmlDesc)
		epoch := extractSnapshotEpoch(xmlDesc)
		parentName := extractSnapshotParent(xmlDesc)
		// Fall back to libvirt's GetParent if XML parsing yielded nothing.
		if parentName == "" {
			if parent, err := snaps[i].GetParent(0); err == nil && parent != nil {
				if pname, err := parent.GetName(); err == nil {
					parentName = pname
				}
				parent.Free()
			}
		}

		isCurrent := false
		if currentSnap != nil {
			curName, _ := currentSnap.GetName()
			isCurrent = curName == name
		}

		snaps[i].Free()

		// Best-effort: enrich with the data size when the snapshot
		// was created. The matching volume lives in the disk pool
		// under "<vmname>.<snapname>". If the pool isn't running
		// or the view isn't visible, the field stays 0 and the
		// frontend shows "—".
		var sizeAtSnap int64
		if domainName != "" {
			if vol, err := c.lookupSnapshotVolume(poolName, domainName+"."+name); err == nil {
				sizeAtSnap = vol.Allocated
			}
		}

		result = append(result, models.Snapshot{
			ID:              name,
			Name:            name,
			CreatedAt:       created,
			CreationTime:    epoch,
			ParentName:      parentName,
			Current:         isCurrent,
			HasMemory:       snapshotHasMemory(xmlDesc),
			SizeAtSnapBytes: sizeAtSnap,
		})
	}

	if currentSnap != nil {
		currentSnap.Free()
	}

	return result, nil
}

func (c *Connector) CreateSnapshot(domainID string, req models.CreateSnapshotRequest) (models.Snapshot, error) {
	dom, err := c.lookupDomain(domainID)
	if err != nil {
		return models.Snapshot{}, err
	}
	defer dom.Free()
	if err := c.disksAnswer(dom, false); err != nil {
		return models.Snapshot{}, err
	}
	seedReferencesMu.RLock()
	defer seedReferencesMu.RUnlock()

	xmlStr := fmt.Sprintf(`<domainsnapshot>
  <name>%s</name>
  <description>%s</description>
</domainsnapshot>`, xmlEscape(req.Name), xmlEscape(req.Description))

	if req.Memory {
		// Full snapshot: disk + RAM. Requires the VM to be running —
		// libvirt would otherwise create a disk-only snapshot silently,
		// which is misleading. Fail fast with a clear message instead.
		state, _, err := dom.GetState()
		if err != nil {
			return models.Snapshot{}, fmt.Errorf("get domain state: %w", err)
		}
		if state != libvirt.DOMAIN_RUNNING {
			return models.Snapshot{}, ErrMemorySnapshotRequiresRunning
		}
		created, err := dom.CreateSnapshotXML(xmlStr, 0)
		if err != nil {
			return models.Snapshot{}, fmt.Errorf("create memory snapshot: %w", busyError(err))
		}
		created.Free()
	} else {
		// A stopped VM: an internal (inside-the-qcow2) snapshot needs no
		// overlay file. The external disk-only form left a root-owned
		// overlay that the VM could not start with (found live on a remote
		// node). It is only for raw or otherwise unsupported disks.
		ways := []libvirt.DomainSnapshotCreateFlags{0, libvirt.DOMAIN_SNAPSHOT_CREATE_DISK_ONLY}
		if state, _, _ := dom.GetState(); state == libvirt.DOMAIN_RUNNING {
			// Disk-only. Try to quiesce the filesystem via the guest agent
			// first (fsfreeze/fsthaw, handled atomically by libvirt itself)
			// for a filesystem-consistent snapshot instead of merely
			// crash-consistent. VMs without a responsive agent fall back to
			// the second way, and those whose disks do not support it to a
			// full snapshot, which stops the VM to save its memory.
			ways = []libvirt.DomainSnapshotCreateFlags{
				libvirt.DOMAIN_SNAPSHOT_CREATE_DISK_ONLY | libvirt.DOMAIN_SNAPSHOT_CREATE_QUIESCE,
				libvirt.DOMAIN_SNAPSHOT_CREATE_DISK_ONLY, 0,
			}
		}
		for _, flags := range ways {
			var created *libvirt.DomainSnapshot
			if created, err = dom.CreateSnapshotXML(xmlStr, flags); err == nil {
				created.Free()
				break
			}
			if err = busyError(err); errors.Is(err, ErrDisksBusy) {
				break // no other way would work now
			}
		}
		if err != nil {
			return models.Snapshot{}, fmt.Errorf("create snapshot: %w", err)
		}
	}

	c.chownDiskChain(dom)

	now := time.Now().UTC()
	snap := models.Snapshot{
		ID:           req.Name,
		Name:         req.Name,
		Description:  req.Description,
		CreatedAt:    now.Format(time.RFC3339),
		CreationTime: now.Unix(),
	}

	// Best-effort: enrich the response with the data size at
	// creation (libvirt `Allocated` on the new volume view).
	if name, _ := dom.GetName(); name != "" {
		poolName := c.diskPoolOfDomain(dom)
		_ = c.RefreshPool(poolName)
		if vol, err := c.lookupSnapshotVolume(poolName, name+"."+req.Name); err == nil {
			snap.SizeAtSnapBytes = vol.Allocated
		}
	}
	return snap, nil
}

// DeleteSnapshot removes a snapshot and returns the libvirt
// "Allocated" of the volume that backed it, so the caller can record
// the freed space in the audit log. Returns 0 when the volume wasn't
// visible (e.g. pool inactive) — the snapshot was still removed.
func (c *Connector) DeleteSnapshot(domainID, snapID string) (int64, error) {
	dom, err := c.lookupDomain(domainID)
	if err != nil {
		return 0, err
	}
	release, err := c.ownDisks(dom)
	if err != nil {
		dom.Free()
		return 0, err
	}
	defer release()
	newDom, changed, err := c.ensureDomainAppArmorLabel(dom)
	if err != nil {
		dom.Free()
		return 0, err
	}
	if changed {
		dom.Free()
		dom = newDom
	}
	defer dom.Free()

	var allocated int64
	if name, _ := dom.GetName(); name != "" {
		poolName := c.diskPoolOfDomain(dom)
		_ = c.RefreshPool(poolName)
		if vol, err := c.lookupSnapshotVolume(poolName, name+"."+snapID); err == nil {
			allocated = vol.Allocated
		}
	}

	snap, err := dom.SnapshotLookupByName(snapID, 0)
	if err != nil {
		return 0, fmt.Errorf("lookup snapshot: %w", err)
	}
	defer snap.Free()

	// Versions before 0.1.24 left them after a revert.
	c.unlayerDrives(dom, snap)

	children, err := snap.ListAllChildren(0)
	if err != nil {
		return 0, fmt.Errorf("list children: %w", err)
	}
	for i := range children {
		children[i].Free()
	}
	if c.isRemote() {
		// The images of that node cannot be examined from here.
		if len(children) > 0 {
			return 0, ErrSnapshotHasChildren
		}
	} else if err := c.checkSnapshotDependents(dom, snap); err != nil {
		return 0, err
	}

	c.chownDiskChain(dom)
	// Without flags libvirt removes this snapshot alone: its changes are merged
	// and the newer ones stay.
	if err := snap.Delete(0); err != nil {
		return 0, snapshotDeleteError(busyError(err), len(children), internalParent(snap))
	}
	c.chownDiskChain(dom)
	return allocated, nil
}

// snapshotDeleteError tells apart the snapshots that libvirt cannot remove yet:
// the disk overlays made over a snapshot kept inside the image (parent), and
// those under newer ones, in old versions or when the newer ones are inside the
// image.
func snapshotDeleteError(err error, children int, parent string) error {
	var lerr libvirt.Error
	if !errors.As(err, &lerr) {
		return err
	}
	switch lerr.Code {
	case libvirt.ERR_CONFIG_UNSUPPORTED, libvirt.ERR_OPERATION_UNSUPPORTED, libvirt.ERR_OPERATION_INVALID, libvirt.ERR_NO_SUPPORT, libvirt.ERR_ARGUMENT_UNSUPPORTED:
		if parent != "" && lerr.Code == libvirt.ERR_OPERATION_UNSUPPORTED {
			return fmt.Errorf("%w: %s", ErrSnapshotParentFirst, parent)
		}
		if children > 0 {
			return fmt.Errorf("%w: %w", ErrSnapshotHasChildren, err)
		}
	}
	return err
}

// internalParent names the snapshot before snap when snap is a disk overlay (made
// with the VM on) and that one is inside the image (made with the VM off).
func internalParent(snap *libvirt.DomainSnapshot) string {
	desc, err := snap.GetXMLDesc(0)
	if err != nil {
		return ""
	}
	if overlays, err := snapshotOverlays(desc); err != nil || len(overlays) == 0 {
		return ""
	}
	parent, err := snap.GetParent(0)
	if err != nil {
		return ""
	}
	defer parent.Free()
	desc, err = parent.GetXMLDesc(0)
	if err != nil {
		return ""
	}
	if overlays, err := snapshotOverlays(desc); err != nil || len(overlays) > 0 {
		return ""
	}
	name, _ := parent.GetName()
	return name
}

// checkSnapshotDependents refuses to delete a snapshot when that would change
// an image under a linked clone or another branch of snapshots.
func (c *Connector) checkSnapshotDependents(dom *libvirt.Domain, snap *libvirt.DomainSnapshot) error {
	desc, err := snap.GetXMLDesc(0)
	if err != nil {
		return err
	}
	overlays, err := snapshotOverlays(desc)
	if err != nil || len(overlays) == 0 {
		return err
	}
	xmlDesc, err := dom.GetXMLDesc(0)
	if err != nil {
		return err
	}
	formats, err := diskFormats(xmlDesc)
	if err != nil {
		return err
	}
	var active []string
	for path, format := range formats {
		if format == "qcow2" && path != "" {
			active = append(active, path)
		}
	}
	return overlayDependents(overlays, active, c.builtOn)
}

// snapshotOverlays lists the images an external snapshot created. Reverting to
// it replaces them, and libvirt then names the new ones in revertDisks.
func snapshotOverlays(desc string) ([]string, error) {
	type disks []struct {
		Kind   string `xml:"snapshot,attr"`
		Source struct {
			File string `xml:"file,attr"`
		} `xml:"source"`
	}
	var x struct {
		Disks  disks `xml:"disks>disk"`
		Revert disks `xml:"revertDisks>disk"`
	}
	if err := xml.Unmarshal([]byte(desc), &x); err != nil {
		return nil, fmt.Errorf("parse snapshot: %w", err)
	}
	var out []string
	for _, d := range append(x.Disks, x.Revert...) {
		if d.Kind == "external" && d.Source.File != "" && !slices.Contains(out, d.Source.File) {
			out = append(out, d.Source.File)
		}
	}
	return out, nil
}

// overlayDependents looks at both images that the deletion of an overlay
// touches: the overlay, which goes away, and the one below, which takes its
// changes. Only the VM's own chain may rest on them.
func overlayDependents(overlays, active []string, builtOn func(images ...string) ([]string, error)) error {
	// above maps each image in use to the one on top of it.
	above := map[string]string{}
	for _, top := range active {
		for range 1000 {
			below, err := backingFileOf(top)
			if err != nil {
				return err
			}
			if below == "" {
				break
			}
			above[below] = top
			top = below
		}
	}
	var found []string
	check := func(image, own string) error {
		users, err := builtOn(image)
		for _, u := range users {
			if u != own && !slices.Contains(found, filepath.Base(u)) {
				found = append(found, filepath.Base(u))
			}
		}
		return err
	}
	for _, o := range overlays {
		if _, err := os.Stat(o); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := check(o, above[o]); err != nil {
			return err
		}
		below, err := backingFileOf(o)
		if err == nil && above[below] == o {
			err = check(below, o)
		}
		if err != nil {
			return err
		}
	}
	if len(found) > 0 {
		return fmt.Errorf("%w: %s", ErrVolumeHasDependents, strings.Join(found, ", "))
	}
	return nil
}

var ErrSnapshotHasChildren = errors.New("snapshot has children")

// ErrSnapshotParentFirst is followed by the name of the older snapshot.
var ErrSnapshotParentFirst = errors.New("this snapshot was made with the VM on, over one made with it off; delete that one first")
var ErrSnapshotAccessPolicy = errors.New("snapshot restore would change the VM access policy")

// libvirt can restore both the live and persistent definitions from a
// snapshot. Older snapshots may have only the main domain definition.
func verifySnapshotAccessPolicy(desc string, current models.VMMeta) error {
	type definition struct {
		Type     string `xml:"type,attr"`
		Metadata struct {
			Meta models.VMMeta `xml:"https://webvm.local/ns meta"`
		} `xml:"metadata"`
	}
	var snapshot struct {
		XMLName  xml.Name    `xml:"domainsnapshot"`
		Domain   *definition `xml:"domain"`
		Inactive *definition `xml:"inactiveDomain"`
	}
	if err := xml.Unmarshal([]byte(desc), &snapshot); err != nil {
		return fmt.Errorf("parse snapshot configuration: %w", err)
	}
	if snapshot.Domain == nil || snapshot.Domain.Type == "" {
		return errors.New("snapshot has no verifiable domain configuration")
	}
	if !snapshot.Domain.Metadata.Meta.SameAccessPolicy(current) ||
		(snapshot.Inactive != nil && !snapshot.Inactive.Metadata.Meta.SameAccessPolicy(current)) {
		return ErrSnapshotAccessPolicy
	}
	return nil
}

func (c *Connector) RevertSnapshot(domainID, snapID string) error {
	dom, err := c.lookupDomain(domainID)
	if err != nil {
		return err
	}
	// It starts the VM if it was on then.
	if err := c.disksAnswer(dom, true); err != nil {
		dom.Free()
		return err
	}
	seedReferencesMu.RLock()
	defer seedReferencesMu.RUnlock()
	release, err := c.ownDisks(dom)
	if err != nil {
		dom.Free()
		return err
	}
	defer release()
	if err := c.checkLinkedClones(dom, true); err != nil {
		dom.Free()
		return err
	}
	newDom, changed, err := c.ensureDomainAppArmorLabel(dom)
	if err != nil {
		dom.Free()
		return err
	}
	if changed {
		dom.Free()
		dom = newDom
	}
	defer dom.Free()

	snap, err := dom.SnapshotLookupByName(snapID, 0)
	if err != nil {
		return fmt.Errorf("lookup snapshot: %w", err)
	}
	defer snap.Free()

	current, err := getDomainVMMeta(dom)
	if err != nil {
		return err
	}
	desc, err := snap.GetXMLDesc(0)
	if err != nil {
		return fmt.Errorf("snapshot xml: %w", err)
	}
	if err := verifySnapshotAccessPolicy(desc, current); err != nil {
		return err
	}
	state, _, stateErr := dom.GetState()
	if stateErr == nil {
		if err := checkSnapshotRevertState(snapshotHasMemory(desc), state); err != nil {
			return err
		}
	}
	if diskSnapshotState.MatchString(desc) {
		stopped, err := asStoppedSnapshot(dom, snap, libvirt.DOMAIN_SNAPSHOT_DELETE_METADATA_ONLY)
		if err != nil {
			return err
		}
		if stopped != nil {
			defer stopped.Free()
			snap = stopped
		}
	}
	done, err := c.keepSnapshotImages(dom)
	if err != nil {
		return err
	}
	err = snap.RevertToSnapshot(0)
	if revertNameTaken(err) {
		time.Sleep(1100 * time.Millisecond)
		err = snap.RevertToSnapshot(0)
	}
	if err = errors.Join(err, done(err == nil)); err != nil {
		return busyError(err)
	}
	c.unlayerDrives(dom, snap)
	c.chownDiskChain(dom)
	return nil
}

// revertNameTaken recognises a revert in the same second as another: libvirt
// names the new image after the time.
func revertNameTaken(err error) bool {
	var lerr libvirt.Error
	return errors.As(err, &lerr) && lerr.Code == libvirt.ERR_CONFIG_UNSUPPORTED &&
		strings.Contains(lerr.Message, "external snapshot file") && strings.Contains(lerr.Message, "already exists")
}

// checkSnapshotRevertState refuses reverting a disk-only snapshot while the
// domain is active: libvirt would otherwise power it off as a side effect.
func checkSnapshotRevertState(hasMemory bool, state libvirt.DomainState) error {
	if !hasMemory && state != libvirt.DOMAIN_SHUTOFF {
		return fmt.Errorf("refusing snapshot reversion: a disk-only snapshot requires the VM to be shut off")
	}
	return nil
}

// snapshotHasMemory reports whether the snapshot captured the domain's RAM
// (<memory snapshot='internal|external'/>). A memory snapshot can be
// reverted while the VM runs — RAM and device state are restored with it.
// Disk-only snapshots can only be reverted with the domain shut off.
func snapshotHasMemory(xmlDesc string) bool {
	s := strings.Index(xmlDesc, "<memory")
	if s < 0 {
		return false
	}
	block := xmlDesc[s:]
	if e := strings.Index(block, ">"); e >= 0 {
		block = block[:e]
	}
	// libvirt writes <memory snapshot='no'/> for disk-only snapshots: that
	// attribute is present but means "no RAM captured".
	for _, mode := range []string{"internal", "external"} {
		if strings.Contains(block, "snapshot='"+mode+"'") || strings.Contains(block, `snapshot="`+mode+`"`) {
			return true
		}
	}
	return false
}

// extractSnapshotCreation returns the <creationTime> as a formatted
// RFC3339 timestamp, or the raw value when it is not an integer.
func extractSnapshotCreation(xmlDesc string) string {
	for _, line := range strings.Split(xmlDesc, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "<creationTime>") {
			ts := strings.TrimSuffix(strings.TrimPrefix(line, "<creationTime>"), "</creationTime>")
			sec, err := strconv.ParseInt(ts, 10, 64)
			if err != nil {
				return ts
			}
			return time.Unix(sec, 0).UTC().Format(time.RFC3339)
		}
	}
	return ""
}

// extractSnapshotEpoch returns the <creationTime> as a raw epoch-seconds
// int64 (0 if missing/unparseable). Used by the tree UI for sortable
// timestamps.
func extractSnapshotEpoch(xmlDesc string) int64 {
	for _, line := range strings.Split(xmlDesc, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "<creationTime>") {
			ts := strings.TrimSuffix(strings.TrimPrefix(line, "<creationTime>"), "</creationTime>")
			sec, err := strconv.ParseInt(ts, 10, 64)
			if err == nil {
				return sec
			}
			return 0
		}
	}
	return 0
}

// extractSnapshotParent returns the <parent><name>...</name></parent>
// value, or "" if there is no parent (i.e. this is a root snapshot).
func extractSnapshotParent(xmlDesc string) string {
	s := strings.Index(xmlDesc, "<parent>")
	if s < 0 {
		s = strings.Index(xmlDesc, "<parent ")
		if s < 0 {
			return ""
		}
	}
	block := xmlDesc[s:]
	e := strings.Index(block, "</parent>")
	if e < 0 {
		return ""
	}
	block = block[:e]
	ns := strings.Index(block, "<name>")
	if ns < 0 {
		ns = strings.Index(block, "<name ")
		if ns < 0 {
			return ""
		}
	}
	block = block[ns:]
	ne := strings.Index(block, "</name>")
	if ne < 0 {
		return ""
	}
	name := strings.TrimPrefix(block[:ne], "<name>")
	name = strings.TrimSpace(name)
	// Handle <name attr='x'>name</name> form.
	if strings.HasPrefix(name, " ") {
		// The "<name " form: extract just the inner text.
		closeTag := strings.Index(name, ">")
		if closeTag >= 0 {
			name = name[closeTag+1:]
		}
	}
	return strings.TrimSpace(name)
}

package libvirt

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"webkvm/internal/backupstore"
	"webkvm/internal/fsutil"
	"webkvm/internal/models"
	"webkvm/internal/sysutil"

	"libvirt.org/go/libvirt"
)

// ErrMemorySnapshotRequiresRunning is returned when a memory snapshot
// is requested for a VM that is not running.
var ErrMemorySnapshotRequiresRunning = errors.New("a memory snapshot requires the VM to be running")

// ExportSnapshots returns snapshot metadata and overlay volume
// paths for the given domain. Used by the backup runner to include
// snapshots in per-VM archives.
//
// The current snapshot's overlay volume is the active disk (which
// is already captured in the per-VM archive as a disks/ entry), so
// we skip its VolumePath to avoid duplicating it. Non-current
// snapshots have their own overlay files that are included.
func (c *Connector) ExportSnapshots(domainID string) ([]backupstore.SnapshotBackup, error) {
	if err := c.ensureConnected(); err != nil {
		return nil, err
	}
	dom, err := c.lookupDomain(domainID)
	if err != nil {
		return nil, err
	}
	defer dom.Free()

	domainName, _ := dom.GetName()
	poolName := c.diskPoolOfDomain(dom)

	// Refresh the pool so snapshot overlay volumes are visible
	// to lookupSnapshotVolume (libvirt's in-memory cache may be
	// stale if a snapshot was just created or deleted).
	_ = c.RefreshPool(poolName)

	snaps, err := dom.ListAllSnapshots(0)
	if err != nil {
		return nil, fmt.Errorf("list snapshots: %w", err)
	}

	currentSnap, _ := dom.SnapshotCurrent(0)
	var currentName string
	if currentSnap != nil {
		currentName, _ = currentSnap.GetName()
		currentSnap.Free()
	}

	result := make([]backupstore.SnapshotBackup, 0, len(snaps)+1)

	// Include the root base disk of each disk's backing chain when it
	// differs from the active disk: a snapshot overlay or a cached cloud
	// base image. Standalone disks are already archived as disks/.
	if domainName != "" {
		xmlDesc, err := dom.GetXMLDesc(0)
		if err != nil {
			return nil, fmt.Errorf("domain XML: %w", err)
		}
		poolPath, err := c.GetPoolPath(poolName)
		if err != nil {
			return nil, fmt.Errorf("resolve pool path: %w", err)
		}
		roots := []string{poolPath}
		if c.cfg != nil && c.cfg.DataDir != "" {
			roots = append(roots, filepath.Join(c.cfg.DataDir, "base-images"))
		}
		baseVolume := ""
		for _, disk := range c.parseDisksFiltered(xmlDesc, true) {
			if disk.Device != "disk" || disk.Source == "" {
				continue
			}
			base, err := rootBackingVolume(disk.Source, roots)
			if err != nil {
				return nil, fmt.Errorf("backing chain of %s: %w", disk.Source, err)
			}
			if base == "" {
				continue
			}
			if baseVolume != "" && baseVolume != base {
				return nil, fmt.Errorf("multiple backing base images are not supported")
			}
			baseVolume = base
		}
		if baseVolume != "" {
			// Synthetic snapshot named "_base" holds the root disk.
			result = append(result, backupstore.SnapshotBackup{
				Name:       "_base",
				VolumePath: baseVolume,
			})
		}
	}

	for i := range snaps {
		name, _ := snaps[i].GetName()
		xmlDesc, _ := snaps[i].GetXMLDesc(0)
		snaps[i].Free()

		if name == "" {
			continue
		}

		snap := backupstore.SnapshotBackup{
			Name:              name,
			DomainSnapshotXML: xmlDesc,
		}

		// For non-current snapshots, locate the overlay volume.
		// The current snapshot's volume is the active disk (already
		// captured in disks/), so we skip it to avoid duplication.
		if name != currentName && domainName != "" {
			if vol, err := c.lookupSnapshotVolume(poolName, domainName+"."+name); err == nil {
				snap.VolumePath = vol.Path
			}
		}

		result = append(result, snap)
	}

	return result, nil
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
	for _, disk := range c.parseDisksFiltered(xmlDesc, true) {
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
		"info", "-U", "--backing-chain", "--output=json", "--", active)
	if err != nil {
		return nil, fmt.Errorf("qemu-img backing chain: %w", err)
	}
	return snapshotBackingRefs(out, vmName, pool, poolPath, active)
}

func qemuImgBackingLayers(active string) ([]string, error) {
	out, err := sysutil.DefaultRunner.RunWithTimeout("qemu-img", 5*time.Second,
		"info", "-U", "--backing-chain", "--output=json", "--", active)
	if err != nil {
		return nil, fmt.Errorf("qemu-img backing chain: %w", err)
	}
	var chain []struct {
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(out, &chain); err != nil {
		return nil, fmt.Errorf("parse backing chain: %w", err)
	}
	if len(chain) == 0 || filepath.Clean(chain[0].Filename) != filepath.Clean(active) {
		return nil, errors.New("invalid backing chain root")
	}
	layers := make([]string, 0, len(chain))
	for _, layer := range chain {
		layers = append(layers, layer.Filename)
	}
	return layers, nil
}

// rootBackingVolume returns the root base image when active has a backing
// chain and the root lives inside one of roots.
func rootBackingVolume(active string, roots []string) (string, error) {
	layers, err := qemuImgBackingLayers(active)
	if err != nil {
		return "", err
	}
	if len(layers) < 2 {
		return "", nil
	}
	root := layers[len(layers)-1]
	resolved, err := fsutil.ResolveInRoots(root, roots)
	if err != nil {
		return "", fmt.Errorf("base image %s: %w", root, err)
	}
	if resolved == filepath.Clean(layers[0]) {
		return "", nil
	}
	return resolved, nil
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
	seedReferencesMu.RLock()
	defer seedReferencesMu.RUnlock()
	dom, err := c.lookupDomain(domainID)
	if err != nil {
		return models.Snapshot{}, err
	}
	defer dom.Free()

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
		if _, err := dom.CreateSnapshotXML(xmlStr, 0); err != nil {
			return models.Snapshot{}, fmt.Errorf("create memory snapshot: %w", err)
		}
	} else {
		// Disk-only. If the VM is running, try to quiesce the
		// filesystem via the guest agent first (fsfreeze/fsthaw,
		// handled atomically by libvirt itself) for a
		// filesystem-consistent snapshot instead of merely
		// crash-consistent. Best-effort: VMs without a responsive
		// guest agent fall back to the existing behavior.
		state, _, _ := dom.GetState()
		var err error
		if state == libvirt.DOMAIN_RUNNING {
			_, err = dom.CreateSnapshotXML(xmlStr, libvirt.DOMAIN_SNAPSHOT_CREATE_DISK_ONLY|libvirt.DOMAIN_SNAPSHOT_CREATE_QUIESCE)
		} else {
			err = fmt.Errorf("not running")
			// A stopped VM: an internal (inside-the-qcow2) snapshot needs no
			// overlay file. The external disk-only form libvirt would
			// otherwise create offline left a root-owned overlay that the
			// VM could not start with (found live on a remote node), and
			// cannot be deleted without starting a helper QEMU. Raw or
			// otherwise unsupported disks fall through to disk-only below.
			if _, ierr := dom.CreateSnapshotXML(xmlStr, 0); ierr == nil {
				err = nil
			}
		}
		if err != nil {
			// Fall back: disk-only without quiesce, then a full
			// snapshot if disk-only itself isn't supported.
			_, err = dom.CreateSnapshotXML(xmlStr, libvirt.DOMAIN_SNAPSHOT_CREATE_DISK_ONLY)
			if err != nil {
				_, err = dom.CreateSnapshotXML(xmlStr, 0)
				if err != nil {
					return models.Snapshot{}, fmt.Errorf("create snapshot: %w", err)
				}
			}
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

	c.chownDiskChain(dom)
	if err := deleteSnapshotLeaf(snap); err != nil {
		return 0, err
	}
	return allocated, nil
}

func deleteSnapshotLeaf(snap *libvirt.DomainSnapshot) error {
	children, err := snap.ListAllChildren(0)
	if err != nil {
		return fmt.Errorf("list children: %w", err)
	}
	for i := range children {
		children[i].Free()
	}
	if err := snapshotLeafError(len(children)); err != nil {
		return err
	}
	return snap.Delete(0)
}

var ErrSnapshotHasChildren = errors.New("snapshot has children")
var ErrSnapshotAccessPolicy = errors.New("snapshot restore would change the VM access policy")

func snapshotLeafError(children int) error {
	if children > 0 {
		return ErrSnapshotHasChildren
	}
	return nil
}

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
	seedReferencesMu.RLock()
	defer seedReferencesMu.RUnlock()
	dom, err := c.lookupDomain(domainID)
	if err != nil {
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
		return err
	}
	if err := verifySnapshotAccessPolicy(desc, current); err != nil {
		return err
	}
	if err := snap.RevertToSnapshot(0); err != nil {
		return err
	}
	c.chownDiskChain(dom)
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

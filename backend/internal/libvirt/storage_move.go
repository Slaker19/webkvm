package libvirt

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"libvirt.org/go/libvirt"

	"webkvm/internal/backupstore"
	"webkvm/internal/models"
	"webkvm/internal/netfile"
	"webkvm/internal/sysutil"
)

// Storage relocation between libvirt pools.
//
// libvirt has no "move this domain's storage" primitive. What it has are
// the three pieces this file composes:
//
//	copy the image       → a faithful sparse-aware copy (copyFile)
//	repoint the domain   → UpdateDiskSource
//	drop the original    → os.Remove + pool refresh
//
// The order matters and is not negotiable: the domain is only repointed
// once the destination file is complete, and the source is only removed
// once the domain no longer references it. A failure at any step leaves
// the VM pointing at a file that exists — either the old one or the new
// one, never at nothing.
//
// Everything here is cold-move only. Relocating the disk of a running
// VM needs a libvirt block-copy job; copying the file underneath a live
// QEMU would produce a torn image, so a running domain is refused rather
// than risked.

// MoveVolumeOpts mirrors compute.MoveVolumeOpts. It is duplicated here
// because internal/libvirt cannot import internal/compute (the compute
// package imports this one), which is the same reason the sentinel
// errors above are declared twice and translated in kvm.go.
type MoveVolumeOpts struct {
	Kind       string
	NewName    string
	KeepSource bool
	OnProgress func(pct float64, stage string)
	Commit     func(last func() error) error
}

// movableDisk is one <disk device='disk'> of a domain. (Named apart from
// ova.go's diskEntry, which models an OVA's disk instead.)
type movableDisk struct {
	target string // dev name, e.g. "vda"
	path   string // current source file
	format string // qcow2 / raw
}

var (
	diskBlockRe  = regexp.MustCompile(`<disk\b[^>]+device='disk'[^>]*>[\s\S]*?</disk>`)
	diskSourceRe = regexp.MustCompile(`<source\b[^>]*file='([^']+)'[^>]*/>`)
	diskTargetRe = regexp.MustCompile(`<target\b[^>]*dev='([^']+)'`)
	diskDriverRe = regexp.MustCompile(`<driver[^>]*type='([^']+)'`)
)

// domainDisks parses the writable disks of a domain's XML.
func domainDisks(xmlDesc string) []movableDisk {
	var out []movableDisk
	for _, block := range diskBlockRe.FindAllString(xmlDesc, -1) {
		src := diskSourceRe.FindStringSubmatch(block)
		tgt := diskTargetRe.FindStringSubmatch(block)
		if len(src) < 2 || len(tgt) < 2 {
			continue
		}
		format := "qcow2"
		if fm := diskDriverRe.FindStringSubmatch(block); len(fm) > 1 {
			format = fm[1]
		}
		out = append(out, movableDisk{target: tgt[1], path: src[1], format: format})
	}
	return out
}

// freeBytes reports the free space of the filesystem holding dir.
func freeBytes(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	if st.Bsize <= 0 {
		return 0, nil
	}
	maxBlocks := uint64(math.MaxInt64) / uint64(st.Bsize)
	if st.Bavail > maxBlocks {
		return math.MaxInt64, nil
	}
	return int64(st.Bavail * uint64(st.Bsize)), nil
}

// sameFilesystem reports whether two paths live on one device, in which
// case a move is a rename (instant) rather than a copy (minutes, and it
// needs room for both copies at once).
func sameFilesystem(a, b string) bool {
	da, db := deviceIDOf(a), deviceIDOf(b)
	// deviceIDOf reports 0 on a stat failure, so two unreadable paths
	// would otherwise "match" and take the rename path — which would
	// then fail across devices. Unknown means "assume different".
	return da != 0 && da == db
}

// copyFile copies a regular file byte for byte, preserving holes, and
// syncs before it reports success: a move deletes the source
// afterwards, so "written" has to mean "on the platter", not "in the
// page cache".
//
// The copy is faithful rather than re-encoded. Disk images carry more
// than the guest data qemu-img convert can see — internal snapshots,
// and the backing-file link that makes a linked clone a clone instead
// of a full copy — and a move is only supposed to change where a disk
// lives.
//
// Holes matter just as much: a 4 GiB raw image holding 1 MiB of data
// occupies 1 MiB, and copying it naively writes out four gigabytes of
// zeroes. On a pool sized for the real usage that alone fills the disk.
// copyFile copies an image file, trying reflink CoW clone first,
// and falling back to a sparse-aware extent copy. If it fails, it leaves
// nothing behind, and a file that was already at dst stays as it was.
func copyFile(src, dst string) error {
	return netfile.CopyFile(src, dst)
}

// MoveDomainStorage relocates every writable disk of a VM into destPool.
func (c *Connector) MoveDomainStorage(id, destPool string, onProgress func(pct float64, stage string), commit func([]models.VolumeRelocation) error) error {
	report := func(pct float64, stage string) {
		if onProgress != nil {
			onProgress(pct, stage)
		}
	}

	dom, err := c.lookupDomain(id)
	if err != nil {
		return err
	}
	defer dom.Free()

	// Until the end the VM cannot start from here: its disks would be
	// deleted under it.
	release, err := c.ownDisks(dom)
	if err != nil {
		return err
	}
	defer release()

	// A live QEMU holds a write lock on its image; copying it would
	// capture a torn state that boots into filesystem repair at best.
	state, _, err := dom.GetState()
	if err != nil {
		return fmt.Errorf("get domain state: %w", err)
	}
	if state == libvirt.DOMAIN_RUNNING || state == libvirt.DOMAIN_PAUSED {
		return ErrDomainMustBeStoppedToMove
	}
	// Snapshots record where the disks are: after the move they could be
	// neither restored nor deleted.
	if n, err := dom.SnapshotNum(0); err != nil {
		return fmt.Errorf("count snapshots: %w", err)
	} else if n > 0 {
		return ErrHasSnapshotsToMove
	}

	destPath, err := c.GetPoolPath(destPool)
	if err != nil {
		return fmt.Errorf("destination pool %q: %w", destPool, err)
	}
	dest, err := c.poolNamed(destPool)
	if err != nil {
		return fmt.Errorf("destination pool %q: %w", destPool, err)
	}
	destShared := dest.isShare()

	xmlDesc, err := dom.GetXMLDesc(0)
	if err != nil {
		return fmt.Errorf("get xml: %w", err)
	}
	disks := domainDisks(xmlDesc)
	if len(disks) == 0 {
		return fmt.Errorf("this VM has no writable disk to move")
	}

	// Disks already in the destination are skipped rather than copied
	// onto themselves.
	var todo []movableDisk
	var total int64
	for _, d := range disks {
		if filepath.Dir(d.path) == filepath.Clean(destPath) {
			continue
		}
		todo = append(todo, d)
		if fi, serr := os.Stat(d.path); serr == nil {
			total += fi.Size()
		}
	}
	if len(todo) == 0 {
		return ErrSamePool
	}

	// A disk of this VM may be the backing file of linked clones —
	// which is the normal state of affairs for a template, the very
	// thing an operator is most likely to move onto a dedicated pool.
	// The clones record an absolute path, so relocating the disk
	// leaves every one of them unopenable, and nothing in the domain
	// XML reveals the dependency.
	for _, d := range todo {
		deps, derr := c.BackingDependentsOfPath(d.path)
		if derr != nil {
			return derr
		}
		if len(deps) > 0 {
			return fmt.Errorf("%w: %s", ErrVolumeHasDependents, strings.Join(deps, ", "))
		}
	}

	// A disk shared with another domain (a shared data disk, or one
	// attached by hand to a second VM) must not move: the cleanup step
	// below deletes the source, and the other domain would be left
	// pointing at a file that no longer exists. Refused up front,
	// before any byte is copied, the same way MoveVolume refuses.
	selfUUID, _ := dom.GetUUIDString()
	selfName, _ := dom.GetName()
	for _, d := range todo {
		atts, aerr := c.PathAttachments(d.path)
		if aerr != nil {
			return fmt.Errorf("check attachments of %s: %w", filepath.Base(d.path), aerr)
		}
		if others := otherDomainAttachments(atts, selfUUID, selfName); len(others) > 0 {
			return fmt.Errorf("%w: %s is also attached to %s",
				ErrVolumeInUse, filepath.Base(d.path), others[0].VMName)
		}
	}

	// Space is checked before the first byte is written: finding out
	// halfway through leaves a truncated image and a full pool.
	if avail, ferr := freeBytes(destPath); ferr == nil && total > 0 && avail < total {
		return fmt.Errorf("%w: need %d MB, %d MB available",
			ErrInsufficientSpace, total/(1<<20), avail/(1<<20))
	}

	report(5, "move_preparing")

	// Something outside WebKVM may still start the VM or write on its disks.
	sources := make([]string, 0, len(todo))
	for _, d := range todo {
		sources = append(sources, d.path)
	}
	changed := backupstore.WatchDisks(sources)

	var copied []movedDisk
	repointed := 0
	// Roll back by deleting what was written and pointing the domain
	// back at the originals, which are still on disk at this stage.
	rollback := func() {
		for i, m := range copied {
			if i < repointed {
				if err := c.UpdateDiskSource(id, m.target, m.from, false); err != nil {
					slog.Error("move_rollback_repoint_failed",
						"vm", id, "target", m.target, "path", m.from, "err", err.Error())
					continue
				}
			}
			_ = netfile.Remove(m.to)
		}
	}

	for i, d := range todo {
		base := strings.TrimSuffix(filepath.Base(d.path), filepath.Ext(d.path))
		ext := filepath.Ext(d.path)
		if ext == "" {
			ext = "." + d.format
		}
		newPath, nerr := VMDiskPath(destPath, base, ext)
		if nerr != nil {
			rollback()
			return fmt.Errorf("pick destination name: %w", nerr)
		}

		report(float64(10+(i*70)/len(todo)), "move_copying")
		// A byte-for-byte copy, not qemu-img convert. Convert rebuilds
		// the image from the guest data it can see, which silently
		// discards everything else the container was carrying:
		// internal snapshots vanish, and an overlay is flattened into
		// a full copy that no longer shares its base. A move is
		// supposed to change where a disk lives, nothing else.
		if cerr := copyFile(d.path, newPath); cerr != nil {
			rollback()
			return fmt.Errorf("copy %s: %w", filepath.Base(d.path), cerr)
		}
		copied = append(copied, movedDisk{from: d.path, to: newPath, target: d.target})
		// A shared netfs pool must not depend on a local backing file that
		// other cluster nodes cannot see.
		if destShared && (d.format == "qcow2" || strings.EqualFold(ext, ".qcow2")) {
			ferr := flattenQcow2IfBacked(newPath)
			if ferr == nil {
				ferr = sameContent(d.path, newPath)
			}
			if ferr != nil {
				rollback()
				return fmt.Errorf("flatten %s: %w", filepath.Base(newPath), ferr)
			}
		}
	}
	if err := changed(); err != nil {
		rollback()
		return err
	}

	// Repoint before touching the source: if this fails, the VM is
	// still valid on its original disk.
	for _, m := range copied {
		repointed++
		if err := c.UpdateDiskSource(id, m.target, m.to, false); err != nil {
			rollback()
			return fmt.Errorf("repoint disk %s: %w", m.target, err)
		}
	}
	// A VM started a moment before runs on the originals.
	if xmlDesc, err = dom.GetXMLDesc(0); err != nil || usesAny(xmlDesc, copied) {
		rollback()
		return errors.Join(backupstore.ErrDisksChanged, err)
	}

	if commit != nil {
		keys, err := c.relocationKeys(copied, destPool)
		if err == nil {
			err = commit(keys)
		}
		if err != nil {
			rollback()
			return fmt.Errorf("commit moved disk ownership: %w", err)
		}
	}

	// Past this point the domain no longer references the originals, so
	// removing them cannot break it. A failure here costs disk space,
	// not correctness — hence a warning rather than a rollback that
	// would undo a completed, working move.
	report(85, "move_cleanup")
	for _, m := range copied {
		if rerr := netfile.Remove(m.from); rerr != nil {
			slog.Warn("move_source_cleanup_failed",
				"vm", id, "path", m.from, "err", rerr.Error())
		}
	}

	c.refreshPoolsFor(append(collectDirs(copied), destPath))
	report(100, "move_done")
	return nil
}

// usesAny reports whether the definition still names an original disk.
func usesAny(xmlDesc string, moved []movedDisk) bool {
	for _, d := range domainDisks(xmlDesc) {
		for _, m := range moved {
			if d.path == m.from {
				return true
			}
		}
	}
	return false
}

// relocationKeys pairs the original pool with the actual destination name
// chosen by VMDiskPath, which may differ when a name was already taken.
func (c *Connector) relocationKeys(done []movedDisk, destPool string) ([]models.VolumeRelocation, error) {
	pools, err := c.poolRefs()
	if err != nil {
		return nil, err
	}
	byPath := make(map[string][]string)
	for _, p := range pools {
		if p.path != "" {
			dir := filepath.Clean(p.path)
			byPath[dir] = append(byPath[dir], p.name)
		}
	}
	var keys []models.VolumeRelocation
	for _, m := range done {
		key := models.VolumeRelocation{
			SourceName: filepath.Base(m.from),
			DestPool:   destPool, DestName: filepath.Base(m.to),
		}
		switch sources := byPath[filepath.Dir(m.from)]; len(sources) {
		case 0: // A disk outside libvirt pools has no pool ownership key.
		case 1:
			key.SourcePool = sources[0]
		default:
			return nil, fmt.Errorf("ambiguous storage pool for disk %q", m.from)
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// otherDomainAttachments filters out the attachments that belong to the
// domain itself (matched by UUID or name, since VolumeAttachment.VMID
// is whichever ID ListDomains reports), leaving only the other domains
// that reference the same file.
func otherDomainAttachments(atts []models.VolumeAttachment, selfUUID, selfName string) []models.VolumeAttachment {
	var out []models.VolumeAttachment
	for _, a := range atts {
		if (selfUUID != "" && a.VMID == selfUUID) || (selfName != "" && (a.VMID == selfName || a.VMName == selfName)) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// movedDisk records one completed disk relocation, so a later failure
// can be rolled back and the source directories refreshed.
type movedDisk struct{ from, to, target string }

// collectDirs returns the distinct source directories of a move.
func collectDirs(done []movedDisk) []string {
	seen := map[string]bool{}
	var dirs []string
	for _, m := range done {
		d := filepath.Dir(m.from)
		if !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// refreshPoolsFor re-scans every pool backing one of the given paths, so
// the UI's volume list matches what is on disk.
func (c *Connector) refreshPoolsFor(paths []string) {
	pools, err := c.recentPools()
	if err != nil {
		return
	}
	want := map[string]bool{}
	for _, p := range paths {
		want[filepath.Clean(p)] = true
	}
	for _, p := range pools {
		if p.path == "" || !want[filepath.Clean(p.path)] {
			continue
		}
		if rerr := c.RefreshPool(p.name); rerr != nil {
			slog.Warn("move_pool_refresh_failed", "pool", p.name, "err", rerr.Error())
		}
	}
}

// MoveVolume relocates a single file (a VM disk or an ISO) between two
// libvirt pools.
func (c *Connector) MoveVolume(srcPool, volName, destPool string, opts MoveVolumeOpts) error {
	if srcPool == destPool {
		return ErrSamePool
	}
	srcDir, err := c.GetPoolPath(srcPool)
	if err != nil {
		return fmt.Errorf("source pool %q: %w", srcPool, err)
	}
	destDir, err := c.GetPoolPath(destPool)
	if err != nil {
		return fmt.Errorf("destination pool %q: %w", destPool, err)
	}

	// The name is rejected outright rather than sanitised: a volume
	// name carrying a path separator is either a bug or an attempt to
	// escape the pool directory.
	if strings.ContainsAny(volName, `/\`) || volName == "." || volName == ".." {
		return fmt.Errorf("invalid volume name %q", volName)
	}
	if strings.Contains(volName, "/") || strings.Contains(volName, "\\") || strings.Contains(volName, "..") {
		return fmt.Errorf("invalid source volume name %q", volName)
	}
	newName := opts.NewName
	if newName == "" {
		newName = volName
	}
	if strings.Contains(newName, "/") || strings.Contains(newName, "\\") || strings.Contains(newName, "..") {
		return fmt.Errorf("invalid destination name %q", newName)
	}

	srcPath := filepath.Join(srcDir, volName)
	destPath := filepath.Join(destDir, newName)
	if rel, rerr := filepath.Rel(srcDir, srcPath); rerr != nil || strings.HasPrefix(rel, "..") || rel == ".." {
		return fmt.Errorf("invalid source path")
	}
	if rel, rerr := filepath.Rel(destDir, destPath); rerr != nil || strings.HasPrefix(rel, "..") || rel == ".." {
		return fmt.Errorf("invalid destination path")
	}
	fi, err := os.Stat(srcPath)
	if err != nil {
		return fmt.Errorf("source volume %q: %w", volName, err)
	}
	if fi.IsDir() {
		return fmt.Errorf("%q is a directory, not a volume", volName)
	}
	if _, serr := os.Stat(destPath); serr == nil {
		return fmt.Errorf("a volume named %q already exists in pool %q", newName, destPool)
	}

	// A file still referenced by a defined domain must not move out
	// from under it: the domain would keep pointing at a path that no
	// longer exists and would fail to start.
	//
	// This covers ISOs as well as disks. A running VM with the ISO in
	// its cdrom keeps working — libvirt already holds the fd — which
	// is exactly what makes it dangerous: the breakage only surfaces
	// at the next boot, long after the move looked successful.
	// (MoveDomainStorage is the supported way to relocate a VM's own
	// disks, since it repoints the domain as part of the operation.)
	//
	// A copy is exempt: the original stays where it is, so nothing
	// that references it is disturbed.
	//
	// The same applies to a linked clone's backing file, which the
	// attachment check above cannot see: that dependency is recorded
	// inside the clone's own qcow2 header, and the disk attached to
	// the VM is the overlay, never the image underneath. Moving the
	// image away leaves every clone built on it unopenable.
	notInUse := func() error {
		if opts.KeepSource {
			return nil
		}
		atts, aerr := c.PathAttachments(srcPath)
		if aerr != nil {
			return fmt.Errorf("check attachments of %s: %w", volName, aerr)
		}
		if len(atts) > 0 {
			return fmt.Errorf("%w (%s)", ErrVolumeInUse, atts[0].VMName)
		}
		deps, derr := c.BackingDependentsOfPath(srcPath)
		if derr != nil {
			return derr
		}
		if len(deps) > 0 {
			return fmt.Errorf("%w: %s", ErrVolumeHasDependents, strings.Join(deps, ", "))
		}
		return nil
	}
	if err := notInUse(); err != nil {
		return err
	}
	changed := backupstore.WatchDisks([]string{srcPath})
	commit := opts.Commit
	if commit == nil {
		commit = func(last func() error) error { return last() }
	}

	report := func(pct float64, stage string) {
		if opts.OnProgress != nil {
			opts.OnProgress(pct, stage)
		}
	}
	report(5, "move_preparing")

	if avail, ferr := freeBytes(destDir); ferr == nil && avail < fi.Size() {
		return fmt.Errorf("%w: need %d MB, %d MB available",
			ErrInsufficientSpace, fi.Size()/(1<<20), avail/(1<<20))
	}

	// Within one filesystem a move is a rename: instant, atomic, and it
	// needs no second copy of the data. Only worth it for a true move —
	// a copy has to duplicate the bytes by definition.
	if !opts.KeepSource && sameFilesystem(srcDir, destDir) {
		report(50, "move_copying")
		if err := commit(func() error { return renameNew(srcPath, destPath) }); err != nil {
			return fmt.Errorf("move %q: %w", volName, err)
		}
		c.refreshPoolsFor([]string{srcDir, destDir})
		report(100, "move_done")
		return nil
	}

	report(10, "move_copying")
	if cerr := copyFile(srcPath, destPath); cerr != nil {
		return fmt.Errorf("copy %q: %w", volName, cerr)
	}

	// The copy may have taken hours: meanwhile somebody else may have moved,
	// attached or written to the original.
	err = commit(func() error {
		if err := errors.Join(changed(), notInUse()); err != nil || opts.KeepSource {
			return err
		}
		report(90, "move_cleanup")
		if rerr := netfile.Remove(srcPath); rerr != nil {
			// The copy is complete and valid, so the operation
			// succeeded; the leftover costs space, not correctness.
			slog.Warn("move_source_cleanup_failed",
				"pool", srcPool, "volume", volName, "err", rerr.Error())
		}
		return nil
	})
	if err != nil {
		_ = netfile.Remove(destPath)
		return fmt.Errorf("move %q: %w", volName, err)
	}

	c.refreshPoolsFor([]string{srcDir, destDir})
	report(100, "move_done")
	return nil
}

// renameNew renames a file, unless there is already one with the new name.
func renameNew(from, to string) error {
	err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	if !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOSYS) {
		return err
	}
	// NFS cannot do it in one step, but it has links.
	if err := os.Link(from, to); err == nil {
		return os.Remove(from)
	}
	if _, err := os.Lstat(to); !errors.Is(err, os.ErrNotExist) {
		return cmp.Or(err, os.ErrExist)
	}
	return os.Rename(from, to)
}

// setBackingFile changes what a qcow2 image says that it is built on, without
// looking at the data. An empty base means nothing.
func setBackingFile(image, base string) error {
	args := []string{"rebase", "-u", "-b", base}
	if base != "" {
		args = append(args, "-F", "qcow2")
	}
	out, err := sysutil.DefaultRunner.RunWithTimeout("qemu-img", time.Minute, append(args, image)...)
	if err != nil {
		return fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// sameContent returns an error unless two qcow2 images hold the same data.
func sameContent(a, b string) error {
	ctx, cancel := diskWork(a, b)
	defer cancel()
	_, err := sysutil.DefaultRunner.Run(ctx, "qemu-img", "compare", "-f", "qcow2", "-F", "qcow2", a, b)
	return err
}

// diskWork returns the context for a command that goes through whole disks.
func diskWork(paths ...string) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), sysutil.DiskTimeout)
	ctx, stop := netfile.While(ctx, paths...)
	return ctx, func() { stop(); cancel() }
}

func flattenQcow2IfBacked(path string) error {
	ctx, cancel := diskWork(path)
	defer cancel()
	info, err := sysutil.Stdout(ctx, "qemu-img", "info", "-f", "qcow2", "--output=json", path)
	if err != nil {
		return err
	}
	var meta struct {
		Base string `json:"backing-filename"`
	}
	if err = json.Unmarshal(info, &meta); err != nil {
		return err
	}
	if meta.Base == "" {
		return nil
	}
	if !filepath.IsAbs(meta.Base) {
		return fmt.Errorf("cannot safely relocate a relative backing chain")
	}
	out, err := sysutil.DefaultRunner.Run(ctx, "qemu-img", "rebase", "-f", "qcow2", "-b", "", path)
	if err != nil {
		return fmt.Errorf("qemu-img rebase: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

package backupstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"webkvm/internal/libvirtbackup"
	"webkvm/internal/models"
	"webkvm/internal/netfile"
	"webkvm/internal/sysutil"
)

// KVMHost tells the runner how a VM is while it copies it.
// *libvirt.Connector implements it.
type KVMHost interface {
	// ShareDisks keeps WebKVM from merging, reverting or moving the images of
	// the VM until release. The VM may start, stop and write.
	ShareDisks(ctx context.Context, id string) (release func(), err error)
	// CurrentVM returns the VM as it is now; ok is false if it was deleted.
	CurrentVM(id string) (vm models.VM, ok bool, err error)
}

// SetKVMHost wires the host before the runner starts.
func (r *Runner) SetKVMHost(host KVMHost) { r.host = host }

// LiveCopier copies the disks of a running VM as they are at one instant.
// *libvirtbackup.Live implements it.
type LiveCopier interface {
	InternalSnapshots(ctx context.Context, path, format string) ([]string, error)
	Flatten(ctx context.Context, vmID, source, format, dir, archiveDir string, compress bool) (path string, err error)
	Copy(ctx context.Context, vmID string, disks []libvirtbackup.LiveDisk, archiveDir string, quiesce func(func() error) error) (paths map[string]string, remove func(), err error)
}

// SetLiveCopier wires the copy of running VMs before the runner starts.
func (r *Runner) SetLiveCopier(live LiveCopier, leftovers func()) {
	r.live, r.liveLeftovers = live, leftovers
}

// archiveRun is what the files of one run have in common.
type archiveRun struct {
	tgt                  Target
	dir                  backupOutputDir
	destDir              string
	host, tsNano, suffix string
	maxSize              int64 // of a disk
}

func (r *Runner) newArchiveRun(tgt Target, destDir string, job Job) archiveRun {
	run := archiveRun{tgt: tgt, destDir: destDir}
	maxSizeMB := r.config().MaxFileSizeMB
	if maxSizeMB <= 0 {
		maxSizeMB = 1 << 20 // 1 TiB in MiB; effectively unlimited
	}
	run.maxSize = int64(maxSizeMB) * 1024 * 1024
	host, err := os.Hostname()
	if err != nil {
		host = "unknown"
	}
	run.host = strings.ReplaceAll(host, " ", "_")
	// One timestamp and random suffix for the whole run, so its files can be
	// told apart from those of the others.
	var ok bool
	if run.tsNano, run.suffix, ok = strings.Cut(job.RunSuffix, "-"); !ok {
		run.tsNano, run.suffix = time.Now().UTC().Format("20060102T150405.000000000Z"), randHex(6)
	}
	return run
}

func (a archiveRun) name(part string) string {
	return backupArchiveName(a.host, a.tsNano, a.suffix, part)
}

// writeVM creates the archive of a VM with what fill writes; fill returns its
// size. A failure leaves nothing behind.
func (a archiveRun) writeVM(vm models.VM, ext string, fill func(w io.Writer) (int64, error)) (JobFile, error) {
	name := a.name(sanitizeVMName(vm.ID) + ext)
	f, err := a.dir.newArchive(name)
	if err != nil {
		return JobFile{}, err
	}
	size, err := func() (int64, error) {
		sealed, err := newArchiveSink(f, a.tgt)
		if err != nil {
			return 0, err
		}
		size, err := fill(sealed)
		if err != nil {
			return 0, err
		}
		return sealed.finish(size)
	}()
	if err != nil {
		f.discard()
		return JobFile{}, err
	}
	if err := f.publish(); err != nil {
		return JobFile{}, err
	}
	return JobFile{Filename: name, Size: size, Kind: "vm", VMID: vm.ID}, nil
}

// vmBar is the part of the progress bar of a run that belongs to one VM.
type vmBar struct {
	from, to int
	vars     map[string]any
	report   func(pct int, stage string, vars map[string]any) // may be nil
}

// newVMBar shares the first percent points of the bar between n VMs.
func newVMBar(report func(int, string, map[string]any), vm models.VM, i, n, percent int) vmBar {
	name := cmp.Or(vm.Name, vm.ID)
	return vmBar{
		from: i * percent / n, to: (i + 1) * percent / n, report: report,
		vars: map[string]any{"name": name, "vm": name, "i": i + 1, "n": n},
	}
}

func (b vmBar) at(pct int, stage string) {
	if b.report != nil {
		b.report(pct, stage, b.vars)
	}
}

// writer moves the bar while the total bytes go through it.
func (b vmBar) writer(w io.Writer, total int64) io.Writer {
	b.at(b.from, "compress_vm")
	if b.report == nil {
		return w
	}
	return &byteProgressWriter{
		w: w, total: max(total, 1), base: b.from, span: max(b.to-b.from, 1), last: b.from,
		on: func(pct int) { b.at(pct, "compress_vm") },
	}
}

// vmBackup is what a run keeps of one VM.
type vmBackup struct {
	files []JobFile
	notes []JobNote
	left  []string // disks that could not be included
}

// archiveContainer streams the export of an Incus container. It is one opaque
// tar.gz, so MaxFileSizeMB does not apply.
func (r *Runner) archiveContainer(ctx context.Context, run archiveRun, vm models.VM, bar vmBar) (vmBackup, error) {
	if r.exportSource == nil {
		r.logger.Error("backup_no_export_source", "vm", vm.ID)
		return vmBackup{}, fmt.Errorf("container %s cannot be backed up: no LXD export source wired", vm.ID)
	}
	ctx, cancel := context.WithTimeout(ctx, sysutil.DiskTimeout)
	defer cancel()
	file, err := run.writeVM(vm, ".tar.gz", func(w io.Writer) (int64, error) {
		// The size of its root disk is an upper bound of the export.
		return r.exportSource(ctx, vm, bar.writer(w, vm.DiskGB<<30))
	})
	if err != nil {
		return vmBackup{}, fmt.Errorf("copy the container: %w", err)
	}
	return vmBackup{files: []JobFile{file}}, nil
}

// archiveVM writes the archive of a KVM VM.
func (r *Runner) archiveVM(ctx context.Context, run archiveRun, vm models.VM, bar vmBar) (out vmBackup, err error) {
	err = r.whileSteady(ctx, vm, func(ctx context.Context, now models.VM) error {
		out, err = r.copyVM(ctx, run, now, bar)
		return err
	})
	if err != nil {
		return vmBackup{}, fmt.Errorf("copy the VM: %w", err)
	}
	return out, nil
}

// copyTries bounds how often a VM is copied again because it changed.
const copyTries = 3

// errVMGone means that the VM was deleted after the run began.
var errVMGone = errors.New("the VM no longer exists")

// current returns vm as it is now.
func (r *Runner) current(vm models.VM) (models.VM, error) {
	if r.host == nil {
		return vm, nil
	}
	now, ok, err := r.host.CurrentVM(vm.ID)
	if err != nil {
		return vm, fmt.Errorf("read the state of the VM: %w", err)
	}
	if !ok {
		return vm, errVMGone
	}
	return now, nil
}

// whileSteady calls do with the VM as it is now, which may not be how it was
// when the run began, and with its images held in place. If the VM starts,
// stops or gets other disks meanwhile, do begins again: what it copied belongs
// to two moments. It returns errVMGone if the VM is deleted.
func (r *Runner) whileSteady(ctx context.Context, vm models.VM, do func(context.Context, models.VM) error) error {
	ctx, cancel := context.WithTimeout(ctx, sysutil.DiskTimeout)
	defer cancel()
	if r.host != nil {
		release, err := r.host.ShareDisks(ctx, vm.ID)
		if err != nil {
			if _, gone := r.current(vm); errors.Is(gone, errVMGone) {
				return gone
			}
			return err
		}
		defer release()
	}
	var sources []string
	for _, d := range vm.Disks {
		if filepath.IsAbs(d.Source) {
			sources = append(sources, d.Source)
		}
	}
	ctx, stop := netfile.While(ctx, sources...)
	defer stop()
	for try := 1; ; try++ {
		start := time.Now()
		now, err := r.current(vm)
		if err != nil {
			return err
		}
		if err = do(ctx, now); err == nil || ctx.Err() != nil {
			return err
		}
		later, lerr := r.current(vm)
		if errors.Is(lerr, errVMGone) {
			return lerr
		}
		if lerr == nil && !steady(now, later, time.Since(start)) {
			err = fmt.Errorf("%w: %w", ErrDisksChanged, err)
		}
		if !errors.Is(err, ErrDisksChanged) || try == copyTries {
			return err
		}
		r.logger.Warn("backup_vm_changed", "vm", vm.ID, "try", try, "err", err)
	}
}

// steady reports whether a VM has gone on as it was, on or off and with the
// same disks, during the time between two readings.
func steady(a, b models.VM, between time.Duration) bool {
	if a.State != b.State || !slices.EqualFunc(a.Disks, b.Disks, func(x, y models.DiskInfo) bool {
		return x.Target == y.Target && x.Source == y.Source
	}) {
		return false
	}
	// Turned off and on again.
	return a.UptimeSec == 0 || b.UptimeSec == 0 || b.UptimeSec+5 >= a.UptimeSec+int64(between.Seconds())
}

// hasProcess reports whether QEMU has the disks open. A VM that suspended
// itself to RAM counts: its state has no name of its own.
func hasProcess(s models.VMState) bool {
	return s == models.VMStateRunning || s == models.VMStatePaused || s == models.VMStateUnknown
}

// copyVM writes the archive of a VM once.
func (r *Runner) copyVM(ctx context.Context, run archiveRun, vm models.VM, bar vmBar) (out vmBackup, err error) {
	// Without a source (tests) the archive keeps its shape.
	vb := VMBackup{ID: vm.ID, DomainXML: "<domain type='kvm'><name>" + xmlEscape(vm.ID) + "</name></domain>"}
	if r.xmlSource != nil {
		if vb.DomainXML, err = r.xmlSource(vm.ID); err != nil {
			return out, fmt.Errorf("domain XML: %w", err)
		}
	}
	var set SnapshotSet
	if r.snapSource != nil {
		if set, err = r.snapSource(vm.ID); err != nil {
			return out, fmt.Errorf("snapshots: %w", err)
		}
	}
	vb.Snapshots = set.Snapshots
	for _, d := range vm.Disks {
		if d.Device == "disk" && d.Source == "" {
			return out, fmt.Errorf("unsupported disk %s", d.Target)
		}
	}
	vb.Disks = filterInTreeDisks(vm.Disks, r.dataDir)

	live := r.live != nil && hasProcess(vm.State)
	unchanged, err := watchImages(imagesToRead(vb.Disks, set.Images, live))
	if err != nil {
		return out, err
	}
	compression := normalizeCompression(run.tgt.Compression)
	file, err := run.writeVM(vm, archiveExt(compression), func(w io.Writer) (int64, error) {
		if live || len(set.FlattenDisks) > 0 {
			bar.at(bar.from, "copy_disks")
		}
		if live {
			omitted, remove, err := r.copyRunning(ctx, vm, &vb, run.maxSize, run.destDir)
			defer remove()
			if err != nil {
				return 0, err
			}
			if len(omitted) > 0 {
				r.logger.Warn("backup_snapshots_omitted", "vm", vm.ID, "snapshots", omitted)
				out.notes = append(out.notes, JobNote{Code: "snapshots_omitted", VMID: vm.ID, Detail: strings.Join(omitted, ", ")})
			}
		}
		remove, err := r.flattenLayers(ctx, vm, &vb, set.FlattenDisks, run.maxSize, run.destDir)
		defer remove()
		if err != nil {
			return 0, err
		}
		var res ProducerResult
		archive := func() (err error) {
			res, err = ProduceVMArchive(ctx, vb, ProducerOpts{
				Compression:   compression,
				ZstdLevel:     run.tgt.ZstdLevel,
				DiskSizeLimit: run.maxSize,
			}, bar.writer(w, vb.size()))
			return err
		}
		if live {
			err = archive()
		} else {
			err = r.withGuestQuiesced(vm, archive)
		}
		if err == nil {
			err = unchanged()
		}
		out.left = res.SkippedDisks
		return res.TotalBytes, err
	})
	if err != nil {
		return out, err
	}
	if len(set.Omitted) > 0 {
		r.logger.Warn("backup_snapshots_unsupported", "vm", vm.ID, "snapshots", set.Omitted)
		out.notes = append(out.notes, JobNote{Code: "snapshots_unsupported", VMID: vm.ID, Detail: strings.Join(set.Omitted, ", ")})
	}
	out.files = []JobFile{file}
	bar.at(bar.to, "compress_vm")
	return out, nil
}

// imagesToRead lists the images that must not change while they are archived.
// A running VM writes on its disks, so QEMU copies those first; the layers
// under them are read directly.
func imagesToRead(disks []models.DiskInfo, images []string, live bool) []string {
	var top []string
	for _, d := range disks {
		top = append(top, d.Source)
	}
	below := slices.DeleteFunc(slices.Clone(images), func(p string) bool { return slices.Contains(top, p) })
	if live {
		return below
	}
	return append(top, below...)
}

// size adds up the files that go into the archive.
func (vm VMBackup) size() (total int64) {
	add := func(source string) {
		if fi, err := statBackupDisk(vm.pathOf(source)); err == nil {
			total += fi.Size()
		}
	}
	for _, d := range vm.Disks {
		add(d.Source)
	}
	for _, s := range vm.Snapshots {
		if s.VolumePath != "" {
			add(s.VolumePath)
		}
	}
	return total
}

// copyRunning puts in vb the disks of a running VM as they are at one instant,
// so the archive does not mix blocks from different moments. It returns the
// snapshots that had to be left out. remove is never nil.
func (r *Runner) copyRunning(ctx context.Context, vm models.VM, vb *VMBackup, limit int64, archiveDir string) (omitted []string, remove func(), err error) {
	remove = func() {}
	sources, err := parseRepackSources(vb.DomainXML)
	if err != nil {
		return nil, remove, fmt.Errorf("read disk formats: %w", err)
	}
	inside := map[string]bool{}
	var disks []libvirtbackup.LiveDisk
	for _, d := range vb.Disks {
		fi, err := os.Stat(d.Source)
		if err != nil || limit > 0 && fi.Size() > limit {
			continue // the producer records why it leaves it out
		}
		format := sources[d.Source].Driver.Type
		names, err := r.live.InternalSnapshots(ctx, d.Source, format)
		if err != nil {
			return nil, remove, err
		}
		for _, n := range names {
			inside[n] = true
		}
		disks = append(disks, libvirtbackup.LiveDisk{Device: d.Target, Source: d.Source, Format: format})
	}
	var snaps []SnapshotBackup
	chain := false
	for _, s := range vb.Snapshots {
		if inside[s.Name] {
			omitted = append(omitted, s.Name)
			continue
		}
		snaps = append(snaps, s)
		chain = chain || s.Name != "_base"
	}
	if !chain {
		snaps = nil // the copies stand alone: they need no base image
	}
	for i := range disks {
		disks[i].KeepBacking = chain
	}
	vb.Snapshots = snaps
	vb.Staged, remove, err = r.live.Copy(ctx, vm.ID, disks, archiveDir, func(start func() error) error {
		return r.withGuestQuiesced(vm, start)
	})
	return omitted, remove, err
}

// flattenLayers replaces in vb the images whose backing files the archive does
// not carry. remove is never nil.
func (r *Runner) flattenLayers(ctx context.Context, vm models.VM, vb *VMBackup, disks []string, limit int64, archiveDir string) (remove func(), err error) {
	var made []string
	remove = func() {
		for _, p := range made {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				r.logger.Warn("backup_staging_not_removed", "path", p, "err", err)
			}
		}
	}
	dir := ""
	flatten := func(source, format string) error {
		if vb.Staged[source] != "" {
			return nil // already copied as one image
		}
		if r.live == nil {
			return fmt.Errorf("%s depends on other images and cannot be archived alone", source)
		}
		p, err := r.live.Flatten(ctx, vm.ID, source, format, dir, archiveDir, false)
		if err != nil {
			return err
		}
		made = append(made, p)
		if vb.Staged == nil {
			vb.Staged = map[string]string{}
		}
		vb.Staged[source] = p
		return nil
	}
	for _, d := range vb.Disks {
		fi, err := os.Stat(d.Source)
		if err != nil || limit > 0 && fi.Size() > limit {
			continue // the producer records why it leaves it out
		}
		if dir == "" {
			dir = filepath.Dir(d.Source)
		}
		if slices.Contains(disks, d.Source) {
			if err := flatten(d.Source, "qcow2"); err != nil {
				return remove, err
			}
		}
	}
	for _, s := range vb.Snapshots {
		if s.Flatten != "" && dir != "" {
			if err := flatten(s.VolumePath, s.Flatten); err != nil {
				return remove, err
			}
		}
	}
	return remove, nil
}

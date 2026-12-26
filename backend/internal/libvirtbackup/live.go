package libvirtbackup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"webkvm/internal/netfile"
	"webkvm/internal/sysutil"
)

// StagingPrefix starts the name of the temporary images that hold the disks of
// a running VM as they were at one instant. They sit next to the disk they
// copy: QEMU can write there, and that is where there is room for disks.
const StagingPrefix = ".webkvm-backup-"

// spaceMargin stays free on the file system of the disks. Filling it would
// pause every VM that has a disk there.
const spaceMargin = 1 << 30

// ErrNoSpace means a copy of the disks of a VM does not fit next to them.
var ErrNoSpace = errors.New("not enough free space to copy the disks of the VM")

// LiveDisk is a file-backed disk of a running VM.
type LiveDisk struct {
	Device string // libvirt target, "vda"
	Source string
	Format string // "qcow2" or "raw"; the copy keeps it
	// KeepBacking makes the copy an overlay of the same backing file as the
	// disk, for archives that carry the chain. Otherwise it stands alone.
	KeepBacking bool
}

// Live copies the disks of running VMs. Reading the image of a running VM
// directly mixes blocks from different moments, so QEMU makes the copy.
type Live struct {
	Runner sysutil.CommandRunner
	free   func(dir string) (free int64, dev uint64, err error) // tests
	poll   time.Duration
}

// NewLive returns a Live that runs commands with runner.
func NewLive(runner sysutil.CommandRunner) *Live {
	return &Live{Runner: runner, free: freeSpace, poll: 500 * time.Millisecond}
}

func freeSpace(dir string) (int64, uint64, error) {
	i, err := netfile.Stat(dir, 10*time.Second)
	return int64(i.Free()), i.Device, err //nolint:gosec // no disk has that many bytes
}

func (l *Live) virsh(ctx context.Context, args ...string) (string, error) {
	out, err := l.Runner.Run(ctx, "env", append([]string{"LC_ALL=C", "virsh"}, args...)...)
	text := strings.TrimSpace(string(out))
	if err != nil {
		return text, fmt.Errorf("virsh %s: %w: %s", args[0], err, text)
	}
	return text, nil
}

func jobField(info, name string) string {
	for _, line := range strings.Split(info, "\n") {
		if v, ok := strings.CutPrefix(line, name+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// Run starts a push backup and waits for its end. quiesce, when set, wraps the
// start: the copy is of that instant, so the guest is frozen only meanwhile.
func (l *Live) Run(ctx context.Context, vmID, backupXML, checkpointXML string, quiesce func(func() error) error) error {
	backupFile, err := writeTempXML(backupXML)
	if err != nil {
		return fmt.Errorf("write backup xml: %w", err)
	}
	defer func() { _ = os.Remove(backupFile) }()
	args := []string{"backup-begin", vmID, "--backupxml", backupFile}
	if checkpointXML != "" {
		checkpointFile, err := writeTempXML(checkpointXML)
		if err != nil {
			return fmt.Errorf("write checkpoint xml: %w", err)
		}
		defer func() { _ = os.Remove(checkpointFile) }()
		args = append(args, "--checkpointxml", checkpointFile)
	}
	started := false
	start := func() error {
		_, err := l.virsh(ctx, args...)
		// A cancelled virsh may have delivered the request already.
		started = err == nil || ctx.Err() != nil
		return err
	}
	if quiesce == nil {
		err = start()
	} else {
		err = quiesce(start)
	}
	if err != nil {
		if started {
			l.abort(vmID)
		}
		return err
	}
	return l.wait(ctx, vmID)
}

func (l *Live) wait(ctx context.Context, vmID string) error {
	tick := time.NewTicker(l.poll)
	defer tick.Stop()
	var unreadable time.Time
	for {
		select {
		case <-ctx.Done():
			l.abort(vmID)
			return ctx.Err()
		case <-tick.C:
		}
		info, err := l.virsh(ctx, "domjobinfo", vmID)
		if err == nil {
			unreadable = time.Time{}
			if jobField(info, "Job type") != "None" {
				continue
			}
		}
		if ctx.Err() != nil {
			continue
		}
		// It ended, or the VM is gone. Only the record of the finished job
		// tells a complete copy from a failed one.
		done, derr := l.virsh(ctx, "domjobinfo", vmID, "--completed", "--anystats")
		if derr == nil && jobField(done, "Operation") == "Backup" {
			if kind := jobField(done, "Job type"); kind != "Completed" {
				reason := jobField(done, "Error message")
				if reason == "" {
					reason = "the VM stopped or the copy was cancelled"
				}
				return fmt.Errorf("copy of the running VM %s: %s", strings.ToLower(kind), reason)
			}
			return nil
		}
		if err == nil {
			return errors.New("libvirt does not say how the copy of the running VM ended")
		}
		// libvirtd may be restarting.
		if unreadable.IsZero() {
			unreadable = time.Now()
		} else if time.Since(unreadable) > 30*time.Second {
			return fmt.Errorf("lost track of the copy of the running VM: %w", err)
		}
	}
}

// abort cancels the copy; libvirt then removes the unfinished files. The
// caller's context may be over already.
func (l *Live) abort(vmID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	info, err := l.virsh(ctx, "domjobinfo", vmID)
	if err != nil || jobField(info, "Operation") != "Backup" || jobField(info, "Job type") == "None" {
		return
	}
	if _, err := l.virsh(ctx, "domjobabort", vmID); err != nil {
		slog.Warn("backup_abort_failed", "vm", vmID, "err", err)
	}
}

type imageInfo struct {
	Backing       string `json:"full-backing-filename"`
	BackingFormat string `json:"backing-filename-format"`
	Snapshots     []struct {
		Name string `json:"name"`
	} `json:"snapshots"`
}

func (l *Live) image(ctx context.Context, path, format string) (info imageInfo, err error) {
	out, err := l.Runner.Run(ctx, "qemu-img", "info", "-U", "--output=json", "-f", format, "--", path)
	if err != nil {
		return info, fmt.Errorf("qemu-img info %s: %w: %s", path, err, strings.TrimSpace(string(out)))
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return info, fmt.Errorf("read qemu-img info of %s: %w", path, err)
	}
	return info, nil
}

// InternalSnapshots names the snapshots kept inside the image itself, such as
// those with memory. A copy of a running VM cannot include them.
func (l *Live) InternalSnapshots(ctx context.Context, path, format string) ([]string, error) {
	if format != "qcow2" {
		return nil, nil
	}
	info, err := l.image(ctx, path, format)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(info.Snapshots))
	for _, s := range info.Snapshots {
		names = append(names, s.Name)
	}
	return names, nil
}

// size returns the bytes a copy of the disk needs, its backing files included.
func (l *Live) size(ctx context.Context, d LiveDisk) (int64, error) {
	fi, err := os.Stat(d.Source)
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("disk %s is not a file: shut down the VM to back it up", d.Device)
	}
	if d.Format == "raw" {
		return fi.Sys().(*syscall.Stat_t).Blocks * 512, nil
	}
	return l.measure(ctx, d.Source, d.Format)
}

// measure returns the bytes of the image and its backing files as one qcow2.
func (l *Live) measure(ctx context.Context, path, format string) (int64, error) {
	out, err := l.Runner.Run(ctx, "qemu-img", "measure", "-U", "--output=json", "-f", format, "-O", "qcow2", path)
	if err != nil {
		return 0, fmt.Errorf("qemu-img measure %s: %w: %s", path, err, strings.TrimSpace(string(out)))
	}
	var m struct {
		Required int64 `json:"required"`
	}
	if err := json.Unmarshal(out, &m); err != nil {
		return 0, fmt.Errorf("read qemu-img measure of %s: %w", path, err)
	}
	return m.Required, nil
}

// Copy writes the disks as they are at one instant and returns where, by
// source path. remove deletes the copies and is never nil. archiveDir is where
// the caller writes the archive: its room counts too if it shares the disk.
func (l *Live) Copy(ctx context.Context, vmID string, disks []LiveDisk, archiveDir string, quiesce func(func() error) error) (paths map[string]string, remove func(), err error) {
	paths = map[string]string{}
	remove = func() {
		for _, p := range paths {
			if err := netfile.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				slog.Warn("backup_staging_not_removed", "path", p, "err", err)
			}
		}
	}
	if len(disks) == 0 {
		return paths, remove, nil
	}
	type room struct {
		need, free int64
		dir        string
	}
	rooms := map[uint64]*room{}
	var archive uint64
	if _, dev, err := l.free(archiveDir); err == nil {
		archive = dev
	}
	for _, d := range disks {
		if d.Format != "qcow2" && d.Format != "raw" {
			return paths, remove, fmt.Errorf("disk %s has format %q: shut down the VM to back it up", d.Device, d.Format)
		}
		need, err := l.size(ctx, d)
		if err != nil {
			return paths, remove, err
		}
		dir := filepath.Dir(d.Source)
		free, dev, err := l.free(dir)
		if err != nil {
			return paths, remove, err
		}
		r := rooms[dev]
		if r == nil {
			r = &room{free: free, dir: dir}
			rooms[dev] = r
		}
		r.need += need
		if dev == archive {
			r.need += need
		}
	}
	for _, r := range rooms {
		if r.free < r.need+spaceMargin {
			return paths, remove, fmt.Errorf("%w: %s has %d MiB free and needs %d MiB; free some space, or shut down the VM before the backup",
				ErrNoSpace, r.dir, r.free>>20, (r.need+spaceMargin)>>20)
		}
	}

	var x strings.Builder
	x.WriteString("<domainbackup mode='push'><disks>")
	run := randomHex(4)
	for _, d := range disks {
		p := filepath.Join(filepath.Dir(d.Source), StagingPrefix+hostTag()+"-"+vmID+"-"+run+"-"+d.Device)
		paths[d.Source] = p
		fmt.Fprintf(&x, "<disk name='%s' type='file'><target file='%s'/><driver type='%s'/></disk>", attr(d.Device), attr(p), d.Format)
	}
	x.WriteString("</disks></domainbackup>")
	if err := l.Run(ctx, vmID, x.String(), "", quiesce); err != nil {
		return paths, remove, err
	}
	for _, d := range disks {
		if !d.KeepBacking || d.Format != "qcow2" {
			continue
		}
		info, err := l.image(ctx, d.Source, d.Format)
		if err != nil {
			return paths, remove, err
		}
		if info.Backing == "" {
			continue
		}
		if info.BackingFormat == "" {
			return paths, remove, fmt.Errorf("disk %s does not record the format of its backing file", d.Device)
		}
		// Not "-u": blocks the disk has cleared must hide those of the backing file.
		if out, err := l.Runner.Run(ctx, "qemu-img", "rebase", "-f", d.Format, "-F", info.BackingFormat, "-b", info.Backing, paths[d.Source]); err != nil {
			return paths, remove, fmt.Errorf("qemu-img rebase %s: %w: %s", d.Device, err, strings.TrimSpace(string(out)))
		}
	}
	return paths, remove, nil
}

// Flatten writes in dir one qcow2 with the content of source and all its
// backing files, for archives that cannot carry the whole chain. The caller
// has checked where those files are, and removes the result. archiveDir, when
// set, is where the archive goes: its room counts too if it shares the disk.
func (l *Live) Flatten(ctx context.Context, vmID, source, format, dir, archiveDir string, compress bool) (string, error) {
	need, err := l.measure(ctx, source, format)
	if err != nil {
		return "", err
	}
	free, dev, err := l.free(dir)
	if err != nil {
		return "", err
	}
	if archiveDir != "" {
		if _, archive, err := l.free(archiveDir); err == nil && archive == dev {
			need *= 2
		}
	}
	if free < need+spaceMargin {
		return "", fmt.Errorf("%w: %s has %d MiB free and needs %d MiB", ErrNoSpace, dir, free>>20, (need+spaceMargin)>>20)
	}
	path := filepath.Join(dir, StagingPrefix+hostTag()+"-"+vmID+"-"+randomHex(4)+"-flat")
	args := []string{"convert", "-U", "-f", format, "-O", "qcow2"}
	if compress {
		args = append(args, "-c")
	}
	if out, err := l.Runner.Run(ctx, "qemu-img", append(args, "--", source, path)...); err != nil {
		_ = netfile.Remove(path)
		return "", fmt.Errorf("qemu-img convert %s: %w: %s", source, err, strings.TrimSpace(string(out)))
	}
	return path, nil
}

// RemoveLeftovers deletes the copies that this host left in dirs when WebKVM
// stopped in the middle of a backup, and cancels those still being written.
func (l *Live) RemoveLeftovers(dirs []string) {
	for _, dir := range dirs {
		if err := netfile.Answers(dir, 5*time.Second); err != nil {
			slog.Warn("backup_leftovers_unchecked", "dir", dir, "err", err)
			continue
		}
		left, _ := filepath.Glob(filepath.Join(dir, StagingPrefix+hostTag()+"-*"))
		for _, p := range left {
			rest := strings.TrimPrefix(filepath.Base(p), StagingPrefix+hostTag()+"-")
			if len(rest) > 36 { // the VM's UUID
				l.abort(rest[:36])
			}
			if err := netfile.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				slog.Warn("backup_staging_not_removed", "path", p, "err", err)
				continue
			}
			slog.Info("backup_staging_removed", "path", p)
		}
	}
}

// hostTag tells apart the copies of nodes that share a pool.
func hostTag() string {
	name, _ := os.Hostname()
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:4])
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func attr(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

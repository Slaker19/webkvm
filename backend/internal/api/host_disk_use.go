package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"webkvm/internal/diskstate"
	"webkvm/internal/models"
	"webkvm/internal/sysutil"
)

// The mount table and the unit files of the host. The tests replace them.
var (
	hostMounts     = diskstate.New()
	systemdUnitDir = "/etc/systemd/system"
)

var errNotMounted = errors.New("nothing is mounted there")

// diskInUseError says why a disk cannot be unmounted or erased now.
type diskInUseError struct {
	path string   // the disk or the mount point
	vms  []string // the VMs that use it, when they are the reason
}

func (e *diskInUseError) Error() string {
	if len(e.vms) > 0 {
		return fmt.Sprintf("%s holds disks of these VMs: %s; stop them or remove the disk from them first", e.path, strings.Join(e.vms, ", "))
	}
	return e.path + " is in use: it has files open, or it is part of swap or of a RAID, LVM, ZFS or btrfs volume"
}

// openExclusive claims a block device for an instant. The kernel refuses it
// while the device or one of its partitions is mounted, even detached or in
// another namespace, or belongs to swap or to a RAID, LVM, ZFS or btrfs volume.
var openExclusive = func(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_EXCL|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err == nil {
		unix.Close(fd)
	}
	return err
}

func deviceBusy(ctx context.Context, path string) bool {
	// Tools like mdadm claim a disk for a moment after changing it.
	for range 10 {
		if !errors.Is(openExclusive(path), unix.EBUSY) {
			return false
		}
		select {
		case <-ctx.Done():
			return true
		case <-time.After(200 * time.Millisecond):
		}
	}
	return true
}

// vmsWithDisks names the VMs that have a disk match accepts. With activeOnly
// the ones that are off do not count.
func (h *Handler) vmsWithDisks(activeOnly bool, match func(source string) bool) ([]string, error) {
	if h.compute == nil {
		return nil, nil
	}
	vms, err := h.compute.ListDomains()
	if err != nil {
		return nil, fmt.Errorf("%w: cannot list the VMs to see whether one uses the disk: %v", errDiskProbeUnavailable, err)
	}
	var names []string
	for _, vm := range vms {
		if activeOnly && (vm.State == models.VMStateShutoff || vm.State == models.VMStateCrashed) {
			continue
		}
		if slices.ContainsFunc(vm.Disks, func(d models.DiskInfo) bool { return match(cmp.Or(d.Source, d.BlockDev)) }) {
			names = append(names, vm.Name)
		}
	}
	return names, nil
}

// isSystemMount reports whether the host or WebKVM itself needs a mount.
func (h *Handler) isSystemMount(mountPoint string) bool {
	return isProtectedSystemMount(mountPoint) || diskstate.IsSystemMount(mountPoint) || pathUnder(mountPoint, h.dataDir())
}

func pathUnder(dir, path string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// assertDiskUnused refuses a disk that is in use without a mount that shows
// it: one that a VM has as its own disk, on or off, or that the kernel holds.
func (h *Handler) assertDiskUnused(ctx context.Context, diskPath string) error {
	real := func(path string) string {
		if target, err := filepath.EvalSymlinks(path); err == nil {
			return target
		}
		return path
	}
	tree, err := diskTree(ctx, diskPath)
	if err != nil {
		return err
	}
	devices := []string{real(diskPath)}
	for _, dev := range tree {
		devices = append(devices, real(dev.Path))
		if dev.Type == "part" && dev.Parent != "" {
			devices = append(devices, real(filepath.Join("/dev", filepath.Base(dev.Parent))))
		}
	}
	vms, err := h.vmsWithDisks(false, func(source string) bool {
		return strings.HasPrefix(source, "/dev/") && slices.Contains(devices, real(source))
	})
	if err != nil {
		return err
	}
	if len(vms) > 0 || deviceBusy(ctx, diskPath) {
		return &diskInUseError{path: diskPath, vms: vms}
	}
	return nil
}

func mountUnitOf(ctx context.Context, mountPoint string) (string, error) {
	out, err := sysutil.DefaultRunner.Run(ctx, "systemd-escape", "--path", "--suffix=mount", mountPoint)
	unit := strings.TrimSpace(string(out))
	if err != nil || !strings.HasSuffix(unit, ".mount") {
		return "", fmt.Errorf("build mount unit name for %s: %v (%s)", mountPoint, err, unit)
	}
	return unit, nil
}

func automountOf(unit string) string { return strings.TrimSuffix(unit, ".mount") + ".automount" }

func (h *Handler) assertCanUnmount(mountPoint string) error {
	if !filepath.IsAbs(mountPoint) { // lsblk shows swap as [SWAP]
		return &diskInUseError{path: mountPoint}
	}
	if h.isSystemMount(mountPoint) {
		return fmt.Errorf("refusing to unmount system mount point %s", mountPoint)
	}
	vms, err := h.vmsWithDisks(true, func(source string) bool { return pathUnder(mountPoint, source) })
	if err != nil {
		return err
	}
	if len(vms) > 0 {
		return &diskInUseError{path: mountPoint, vms: vms}
	}
	return nil
}

// unmountPath unmounts a file system and removes what would mount it again.
// One in use stays as it was: detaching it (umount -l) would leave whoever has
// files open writing to a disk that looks free.
func (h *Handler) unmountPath(ctx context.Context, mountPoint string) error {
	if err := h.assertCanUnmount(mountPoint); err != nil {
		return err
	}
	unit, unitErr := mountUnitOf(ctx, mountPoint)
	systemctl := func(args ...string) (string, error) {
		out, err := sysutil.DefaultRunner.Run(ctx, "systemctl", args...)
		return strings.TrimSpace(string(out)), err
	}
	// systemd unmounts in the namespace of the host, not in the one of this
	// service. The mount goes before its automount: stopping the automount
	// detaches what is mounted there, used or not.
	known := false
	if unitErr == nil {
		if _, err := systemctl("stop", unit); err == nil {
			known = true
		} else {
			state, _ := systemctl("is-active", unit)
			if state == "active" {
				return &diskInUseError{path: mountPoint}
			}
			known = state == "failed"
		}
	}
	if hostMounts.Mounted(mountPoint) { // no systemd, or a mount only of this service
		if _, err := sysutil.DefaultRunner.Run(ctx, "umount", mountPoint); err != nil {
			return &diskInUseError{path: mountPoint}
		}
	} else if !known {
		return fmt.Errorf("%s: %w", mountPoint, errNotMounted)
	}
	if unitErr != nil {
		return nil
	}
	_, _ = systemctl("stop", automountOf(unit))
	for _, name := range []string{automountOf(unit), unit} {
		_, _ = systemctl("disable", name)
		path := filepath.Join(systemdUnitDir, name)
		if content, err := os.ReadFile(path); err == nil && isWebKVMGeneratedUnit(string(content)) {
			_ = os.Remove(path)
		}
	}
	_, _ = systemctl("daemon-reload")
	return nil
}

// unmountDisk unmounts everything on a disk, and disarms the automounts that
// would mount it again.
func (h *Handler) planUnmount(ctx context.Context, diskPath string) (mounts, mounted []string, err error) {
	if err := h.assertNotSystemDisk(ctx, diskPath); err != nil {
		return nil, nil, err
	}
	devices, err := diskTree(ctx, diskPath)
	if err != nil {
		return nil, nil, err
	}
	var paths []string
	for _, dev := range devices {
		paths = append(paths, dev.Path)
		if points := nonEmpty(dev.MountPoints); len(points) > 0 {
			mounted = append(mounted, dev.Path)
			mounts = append(mounts, points...)
		}
	}
	declared := hostMounts.Resolve(ctx).ForDisk(diskPath, paths)
	for _, point := range declared.MountPoints {
		unit, err := mountUnitOf(ctx, point)
		if err == nil && !slices.Contains(mounts, point) &&
			(slices.Contains(declared.Units, unit) || slices.Contains(declared.Units, automountOf(unit))) {
			mounts = append(mounts, point)
		}
	}
	for _, point := range mounts {
		if err := h.assertCanUnmount(point); err != nil {
			return nil, nil, err
		}
	}
	return mounts, mounted, nil
}

func (h *Handler) unmountDisk(ctx context.Context, diskPath string) ([]string, error) {
	mounts, mounted, err := h.planUnmount(ctx, diskPath)
	if err != nil {
		return nil, err
	}
	// Mounts inside other mounts go first.
	slices.Sort(mounts)
	slices.Reverse(mounts)
	unmounted := []string{}
	for _, point := range slices.Compact(mounts) {
		if err := h.unmountPath(ctx, point); err != nil && !errors.Is(err, errNotMounted) {
			return unmounted, err
		}
		unmounted = append(unmounted, point)
	}
	for _, dev := range mounted {
		if deviceBusy(ctx, dev) {
			return unmounted, &diskInUseError{path: dev}
		}
	}
	return unmounted, nil
}

// freeDisks checks that the disks can be erased. With unmount it unmounts them
// before.
func (h *Handler) freeDisks(ctx context.Context, disks []string, unmount bool) error {
	for _, disk := range disks {
		if err := h.assertNotSystemDisk(ctx, disk); err != nil {
			return err
		}
	}
	if unmount {
		for _, disk := range disks {
			if _, _, err := h.planUnmount(ctx, disk); err != nil {
				return err
			}
		}
		for _, disk := range disks {
			if _, err := h.unmountDisk(ctx, disk); err != nil {
				return err
			}
		}
	}
	for _, disk := range disks {
		if err := h.assertDiskNotMounted(ctx, disk); err != nil {
			return err
		}
	}
	return nil
}

// UnmountHostDisk unmounts a host disk, partition, or mount point.
// Restricted to administrators.
func (h *Handler) UnmountHostDisk(w http.ResponseWriter, r *http.Request) {
	var req models.UnmountHostDiskRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	diskPath := strings.TrimSpace(req.Path)
	mountPoint := strings.TrimSpace(req.MountPoint)
	if diskPath == "" && mountPoint == "" {
		jsonErr(w, http.StatusBadRequest, "path or mount_point is required")
		return
	}
	if diskPath != "" {
		if diskPath = filepath.Clean(diskPath); !strings.HasPrefix(diskPath, "/dev/") {
			jsonErr(w, http.StatusBadRequest, "path must be a disk or a partition under /dev")
			return
		}
	}
	if mountPoint != "" {
		if mountPoint = filepath.Clean(mountPoint); !filepath.IsAbs(mountPoint) {
			jsonErr(w, http.StatusBadRequest, "mount_point must be an absolute path")
			return
		}
		if h.isSystemMount(mountPoint) {
			jsonErr(w, http.StatusForbidden, "refusing to unmount system mount point "+mountPoint)
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	unmounted := []string{}
	if diskPath != "" {
		points, err := h.unmountDisk(ctx, diskPath)
		if err != nil {
			diskGuardErr(w, err)
			return
		}
		unmounted = points
	}
	if mountPoint != "" && !slices.Contains(unmounted, mountPoint) {
		if err := h.unmountPath(ctx, mountPoint); err != nil {
			diskGuardErr(w, err)
			return
		}
		unmounted = append(unmounted, mountPoint)
	}

	h.audit.Log(auditFor(r, "host.disk_unmount", cmp.Or(diskPath, mountPoint), map[string]any{
		"path":        diskPath,
		"mount_point": mountPoint,
		"unmounted":   unmounted,
	}))
	jsonResp(w, http.StatusOK, map[string]any{
		"status":    "unmounted",
		"unmounted": unmounted,
	})
}

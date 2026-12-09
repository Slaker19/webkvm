package libvirt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"webkvm/internal/fsutil"
	"webkvm/internal/imgsafe"
	"webkvm/internal/models"
	"webkvm/internal/sysutil"
)

func diskBasename(name string) bool {
	return filepath.IsLocal(name) && name == filepath.Base(name) && name != "."
}

func diskFDPath(f *os.File) string {
	return fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), f.Fd())
}

// publishDisk runs the writer against a private directory on the destination
// filesystem. The hard link is the exclusive publication step.
func publishDisk(pool *os.Root, name string, write func(string) error) (*os.File, error) {
	if !diskBasename(name) {
		return nil, fmt.Errorf("invalid destination disk name %q", name)
	}
	if _, err := pool.Lstat(name); err == nil {
		return nil, fmt.Errorf("destination disk %q already exists: %w", name, os.ErrExist)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	poolDir, err := pool.Open(".")
	if err != nil {
		return nil, err
	}
	defer poolDir.Close()
	stage := ".webkvm-disk-" + uuid.NewString()
	if err := pool.Mkdir(stage, 0o700); err != nil {
		return nil, err
	}
	dir, err := pool.OpenRoot(stage)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	stageDir, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer stageDir.Close()
	var info unix.Stat_t
	if err := unix.Fstat(int(stageDir.Fd()), &info); err != nil {
		return nil, err
	}
	if info.Uid != uint32(os.Geteuid()) || info.Mode&0o777 != 0o700 {
		return nil, fmt.Errorf("disk staging directory is not private")
	}
	defer func() {
		created, err := stageDir.Stat()
		current, currentErr := pool.Lstat(stage)
		if err == nil && currentErr == nil && os.SameFile(created, current) {
			_ = pool.Remove(stage)
		}
	}()
	defer dir.Remove("disk")
	// Pass qemu-img a path through the open directory, not the pool's
	// mutable path. Keep the directory open until the command exits.
	if err := write(diskFDPath(stageDir) + "/disk"); err != nil {
		return nil, err
	}
	disk, err := dir.Open("disk")
	if err != nil {
		return nil, err
	}
	if err := unix.Linkat(int(stageDir.Fd()), "disk", int(poolDir.Fd()), name, 0); err != nil {
		disk.Close()
		return nil, fmt.Errorf("publish destination disk %q: %w", name, err)
	}
	// Keep the inode alive until commit or rollback so its identity cannot
	// be confused with a replacement that reuses the same inode number.
	return disk, nil
}

func removePublishedDisk(pool *os.Root, name string, disk *os.File) error {
	created, err := disk.Stat()
	if err != nil {
		return err
	}
	current, err := pool.Lstat(name)
	if os.IsNotExist(err) || (err == nil && !os.SameFile(created, current)) {
		return nil
	}
	if err != nil {
		return err
	}
	return pool.Remove(name)
}

func (c *Connector) activeDiskPoolPath(name string, allowTemplate bool) (string, error) {
	allowed := false
	for _, purpose := range strings.Split(c.poolPurpose(name), ",") {
		purpose = strings.TrimSpace(purpose)
		if purpose == PoolPurposeDisk || (allowTemplate && purpose == PoolPurposeTemplate) {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", fmt.Errorf("storage pool %q is not designated for these disks", name)
	}
	pool, err := c.conn.LookupStoragePoolByName(name)
	if err != nil {
		return "", err
	}
	defer pool.Free()
	active, err := pool.IsActive()
	if err != nil {
		return "", err
	}
	if !active {
		return "", fmt.Errorf("storage pool %q is inactive", name)
	}
	xmlDesc, err := pool.GetXMLDesc(0)
	if err != nil {
		return "", err
	}
	switch extractPoolType(xmlDesc) {
	case "dir", "fs", "netfs":
	default:
		return "", fmt.Errorf("storage pool %q does not support file-based disk publication", name)
	}
	path := extractPoolPath(xmlDesc)
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("storage pool %q has no absolute filesystem path", name)
	}
	return filepath.Clean(path), nil
}

func diskPathMatches(path string, file *os.File) bool {
	held, err := file.Stat()
	current, pathErr := os.Stat(path)
	return err == nil && pathErr == nil && os.SameFile(held, current)
}

func (c *Connector) cachedBaseRoot(req models.CreateVMRequest) (string, error) {
	if req.BaseImagePool != "" {
		return c.activeDiskPoolPath(req.BaseImagePool, true)
	}
	if c.cfg == nil || !filepath.IsAbs(c.cfg.DataDir) {
		return "", fmt.Errorf("legacy base image directory is not configured")
	}
	legacy, err := filepath.EvalSymlinks(filepath.Join(c.cfg.DataDir, "base-images"))
	if err != nil {
		return "", err
	}
	if !fsutil.InRoots(legacy, []string{c.cfg.DataDir}) {
		return "", fmt.Errorf("legacy base image directory is outside the data directory")
	}
	return legacy, nil
}

func openCachedBase(rootPath, name string) (string, *os.File, error) {
	if !diskBasename(name) {
		return "", nil, fmt.Errorf("invalid cached base image name")
	}
	dir, err := filepath.EvalSymlinks(rootPath)
	if err != nil {
		return "", nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	path, err := fsutil.ResolveInRoots(filepath.Join(dir, name), []string{dir})
	if err != nil {
		return "", nil, err
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return "", nil, err
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || !diskPathMatches(path, f) {
		f.Close()
		return "", nil, fmt.Errorf("cached base image changed or is not a regular file")
	}
	return path, f, nil
}

func (c *Connector) prepareBaseImageDisk(pool *os.Root, poolName, name, backingPath string, backing *os.File, sizeBytes uint64) (*os.File, error) {
	disk, err := publishDisk(pool, name, func(staged string) error {
		return writeBaseImageOverlay(backingPath, backing, staged, sizeBytes)
	})
	if err != nil {
		return nil, fmt.Errorf("create disk from cached base image: %w", err)
	}
	if err := c.RefreshPool(poolName); err != nil {
		defer disk.Close()
		return nil, errors.Join(fmt.Errorf("refresh disk pool after base image clone: %w", err), removePublishedDisk(pool, name, disk))
	}
	return disk, nil
}

func writeBaseImageOverlay(backingPath string, backing *os.File, staged string, sizeBytes uint64) error {
	if err := imgsafe.CheckStandaloneQCOW2Header(backing); err != nil {
		return fmt.Errorf("base image must be a standalone qcow2 disk: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	out, err := sysutil.DefaultRunner.Run(ctx, "qemu-img", "info", "--output=json", "-f", "qcow2", "--", diskFDPath(backing))
	if err != nil {
		return fmt.Errorf("inspect base image: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	var info struct {
		Format      string `json:"format"`
		VirtualSize uint64 `json:"virtual-size"`
		BackingFile string `json:"backing-filename"`
		Specific    struct {
			Data struct {
				DataFile string `json:"data-file"`
			} `json:"data"`
		} `json:"format-specific"`
	}
	if err := json.Unmarshal(out, &info); err != nil || info.Format != "qcow2" || info.VirtualSize == 0 ||
		info.BackingFile != "" || info.Specific.Data.DataFile != "" {
		return fmt.Errorf("base image must be a standalone qcow2 disk")
	}
	if sizeBytes > 0 && sizeBytes < info.VirtualSize {
		return fmt.Errorf("requested disk is smaller than the base image virtual size")
	}
	// -u records the persistent path without reopening it. The size came
	// from the already-open backing file, not from resolving that path again.
	size := strconv.FormatUint(max(sizeBytes, info.VirtualSize), 10)
	out, err = sysutil.DefaultRunner.Run(ctx, "qemu-img", "create", "-u",
		"-f", "qcow2", "-F", "qcow2", "-b", backingPath, "--", staged, size)
	if err != nil {
		return fmt.Errorf("create copy-on-write disk: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

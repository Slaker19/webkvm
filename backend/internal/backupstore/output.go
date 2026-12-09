package backupstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

type backupOutputDir struct {
	*os.File
}

// Resolve configured symlinks once, then open the checked path without
// following any further symlinks. Walk one component at a time so both
// directory creation and later archive writes use pinned parent handles.
func openBackupOutputDir(path, dataDir string) (backupOutputDir, error) {
	cleaned := filepath.Clean(path)
	if !filepath.IsAbs(cleaned) {
		return backupOutputDir{}, ValidateTargetPath(path, dataDir)
	}
	resolved := resolveForCheck(cleaned)
	if err := validateResolvedTargetPath(cleaned, resolved, dataDir); err != nil {
		return backupOutputDir{}, err
	}
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return backupOutputDir{}, fmt.Errorf("%w: open filesystem root: %v", ErrTargetPathUnwritable, err)
	}
	dir := backupOutputDir{os.NewFile(uintptr(fd), "/")}
	for _, name := range strings.Split(strings.TrimPrefix(resolved, "/"), "/") {
		if name == "" {
			continue
		}
		next, err := dir.openOrMakeDir(name)
		_ = dir.Close()
		if err != nil {
			return backupOutputDir{}, fmt.Errorf("%w: open destination %q: %v", ErrTargetPathUnwritable, resolved, err)
		}
		dir = next
	}
	return dir, nil
}

func (d backupOutputDir) openOrMakeDir(name string) (backupOutputDir, error) {
	parent := int(d.Fd())
	const flags = unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Openat(parent, name, flags, 0)
	if errors.Is(err, unix.ENOENT) {
		if err := unix.Mkdirat(parent, name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
			return backupOutputDir{}, err
		}
		fd, err = unix.Openat(parent, name, flags, 0)
	}
	if err != nil {
		return backupOutputDir{}, err
	}
	return backupOutputDir{os.NewFile(uintptr(fd), name)}, nil
}

func (d backupOutputDir) create(name string, access int) (*os.File, error) {
	if name == "" || name == "." || name == ".." || name != filepath.Base(name) {
		return nil, fmt.Errorf("invalid backup filename %q", name)
	}
	fd, err := unix.Openat(int(d.Fd()), name, access|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_CREAT|unix.O_EXCL, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), name), nil
}

func (d backupOutputDir) remove(name string) error {
	return unix.Unlinkat(int(d.Fd()), name, 0)
}

func (r *Runner) writeConfigBackup(ctx context.Context, dir backupOutputDir, name string, tgt Target, beforeLatest func()) (int64, error) {
	f, err := dir.create(name, os.O_RDWR)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrTargetPathUnwritable, err)
	}
	size, err := r.writeConfigArchive(ctx, f, tgt)
	if err != nil {
		_ = f.Close()
		_ = dir.remove(name)
		return 0, err
	}
	if beforeLatest != nil {
		beforeLatest()
	}
	// Copy from the same file the producer wrote. Reopening by name could
	// pick up a different file after another writer changes the directory.
	latestErr := copyConfigGlobal(dir, f, size)
	if err := f.Close(); err != nil {
		_ = dir.remove(name)
		return 0, err
	}
	if latestErr != nil {
		r.logger.Warn("backup_config_global_failed", "target", tgt.ID, "err", latestErr)
	}
	return size, nil
}

// Publish the latest configuration only after its copy has completed.
// All operations are relative to the open config directory.
func copyConfigGlobal(dir backupOutputDir, src *os.File, size int64) error {
	configDir, err := dir.openOrMakeDir(filepath.Dir(configGlobalRel))
	if err != nil {
		return err
	}
	defer configDir.Close()

	tempName := ".webkvm-config-" + randHex(8)
	dst, err := configDir.create(tempName, os.O_WRONLY)
	if err != nil {
		return err
	}
	_, err = io.CopyN(dst, io.NewSectionReader(src, 0, size), size)
	if err == nil {
		err = dst.Sync()
	}
	if closeErr := dst.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		fd := int(configDir.Fd())
		err = unix.Renameat(fd, tempName, fd, filepath.Base(configGlobalRel))
	}
	if err != nil {
		_ = configDir.remove(tempName)
	}
	return err
}

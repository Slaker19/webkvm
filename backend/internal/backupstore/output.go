package backupstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"webkvm/internal/netfile"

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

// archiveFile is a file of a run while it is written. It has another name until
// it is whole: what a crash leaves behind must not pass for a backup.
type archiveFile struct {
	io.WriteCloser
	dir        backupOutputDir
	name, temp string
}

const partialSuffix = ".partial"

func (d backupOutputDir) newArchive(name string) (*archiveFile, error) {
	a := &archiveFile{dir: d, name: name, temp: "." + name + partialSuffix}
	f, err := d.create(a.temp, os.O_WRONLY)
	if err != nil {
		return nil, fmt.Errorf("%w: create: %w", ErrTargetPathUnwritable, err)
	}
	if a.WriteCloser, err = netfile.NewWriter(f); err != nil {
		a.remove()
		return nil, fmt.Errorf("%w: %w", ErrTargetPathUnwritable, err)
	}
	return a, nil
}

func (a *archiveFile) Write(p []byte) (int, error) {
	n, err := a.WriteCloser.Write(p)
	if err != nil {
		return n, fmt.Errorf("%w: %w", ErrTargetPathUnwritable, err)
	}
	return n, nil
}

// publish gives the file its name once all of it is on the disk of the target.
func (a *archiveFile) publish() error {
	var err error
	if f, local := a.WriteCloser.(*os.File); local {
		err = f.Sync()
	}
	if err = errors.Join(err, a.Close()); err == nil {
		fd := int(a.dir.Fd())
		err = unix.Renameat(fd, a.temp, fd, a.name)
	}
	if err != nil {
		a.remove()
		return fmt.Errorf("%w: %w", ErrTargetPathUnwritable, err)
	}
	return nil
}

func (a *archiveFile) discard() {
	_ = a.Close()
	a.remove()
}

// remove does not wait for a server that does not answer.
func (a *archiveFile) remove() {
	fd, done := int(a.dir.Fd()), make(chan struct{})
	go func() {
		defer close(done)
		_ = unix.Unlinkat(fd, a.temp, 0)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
	}
}

var partialArchive = regexp.MustCompile(`^\d{8}T\d{6}\..*\.partial$`)

// removePartials deletes what the interrupted runs of this host left. Another
// host with the same name may be writing now, so a recent file stays.
func (d backupOutputDir) removePartials(host string) {
	fd, err := unix.Openat(int(d.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	list := os.NewFile(uintptr(fd), ".")
	defer list.Close()
	names, _ := list.Readdirnames(-1)
	for _, name := range names {
		rest, ours := strings.CutPrefix(name, ".webkvm-"+host+"-")
		if !ours || !partialArchive.MatchString(rest) {
			continue
		}
		var st unix.Stat_t
		if unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && time.Since(time.Unix(st.Mtim.Unix())) > time.Hour {
			_ = d.remove(name)
		}
	}
}

func (r *Runner) writeConfigBackup(ctx context.Context, dir backupOutputDir, name string, tgt Target, beforeLatest func()) (int64, error) {
	// It goes to two places, and reading it back from a share would be slow.
	staging := filepath.Join(r.dataDir, stagingName)
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return 0, err
	}
	f, err := os.CreateTemp(staging, "config-")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	size, err := r.writeSealedConfig(ctx, f, tgt)
	if err != nil {
		return 0, err
	}
	if err := dir.copyArchive(name, f, size); err != nil {
		return 0, err
	}
	if beforeLatest != nil {
		beforeLatest()
	}
	if err := copyConfigGlobal(dir, f, size); err != nil {
		r.logger.Warn("backup_config_global_failed", "target", tgt.ID, "err", err)
	}
	return size, nil
}

func (d backupOutputDir) copyArchive(name string, src io.ReaderAt, size int64) error {
	out, err := d.newArchive(name)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(out, io.NewSectionReader(src, 0, size), size); err != nil {
		out.discard()
		return err
	}
	return out.publish()
}

// Publish the latest configuration. All operations are relative to the open
// config directory.
func copyConfigGlobal(dir backupOutputDir, src io.ReaderAt, size int64) error {
	configDir, err := dir.openOrMakeDir(filepath.Dir(configGlobalRel))
	if err != nil {
		return err
	}
	defer configDir.Close()
	_ = configDir.remove("." + filepath.Base(configGlobalRel) + partialSuffix) // of an interrupted run
	return configDir.copyArchive(filepath.Base(configGlobalRel), src, size)
}

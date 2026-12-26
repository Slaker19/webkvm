package backupstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"webkvm/internal/safego"
)

// ErrDisksChanged means that a disk was written while it was being read, so the
// copy mixes two moments. The usual reason is a VM that started meanwhile.
var ErrDisksChanged = errors.New("the disks of the VM changed while they were being copied")

type imageState struct {
	dev, ino uint64
	size     int64
	mtime    int64
}

var imageQueries safego.Group[imageState]
var sizeQueries safego.Group[os.FileInfo]

func statBackupDisk(path string) (os.FileInfo, error) {
	return sizeQueries.Ask(path, shareWaitRead, func() (os.FileInfo, error) { return os.Stat(path) })
}

func stateOf(path string) (imageState, error) {
	return imageQueries.Ask(path, shareWaitRead, func() (imageState, error) {
		f, err := os.Open(path) // NFS revalidates the image on open.
		if errors.Is(err, os.ErrNotExist) {
			return imageState{}, nil
		} // producer reports omitted disks
		if err != nil {
			return imageState{}, err
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			return imageState{}, err
		}
		s := imageState{size: fi.Size(), mtime: fi.ModTime().UnixNano()}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			s.dev, s.ino = uint64(st.Dev), st.Ino
		}
		return s, nil
	})
}

// WatchDisks notes how the images at paths are now. The function it returns
// fails with ErrDisksChanged if any was written, replaced or removed since.
func WatchDisks(paths []string) func() error {
	check, err := watchImages(paths)
	if err != nil {
		return func() error { return err }
	}
	return check
}

func watchImages(paths []string) (func() error, error) {
	before := make(map[string]imageState, len(paths))
	for _, p := range paths {
		s, err := stateOf(p)
		if err != nil {
			return nil, fmt.Errorf("inspect disk %s: %w", filepath.Base(p), err)
		}
		before[p] = s
	}
	return func() error {
		for p, s := range before {
			now, err := stateOf(p)
			if err != nil {
				return fmt.Errorf("recheck disk %s: %w", filepath.Base(p), err)
			}
			if now != s {
				return fmt.Errorf("%w (%s)", ErrDisksChanged, filepath.Base(p))
			}
		}
		return nil
	}, nil
}

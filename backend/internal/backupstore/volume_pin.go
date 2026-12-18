package backupstore

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// A pinned local destination must already exist. Never create its directories
// before confirming that the expected filesystem is mounted.
func (t Target) checkVolume(fd *os.File) error {
	id := t.VolumeUUID
	if id == "" {
		return nil
	}
	if t.Type != TargetLocal || strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
		return fmt.Errorf("invalid local backup volume UUID")
	}
	var dev, dir unix.Stat_t
	if err := unix.Stat(filepath.Join("/dev/disk/by-uuid", id), &dev); err != nil {
		return fmt.Errorf("backup volume unavailable: %w", err)
	}
	var err error
	if fd == nil {
		err = unix.Stat(t.Path, &dir)
	} else {
		err = unix.Fstat(int(fd.Fd()), &dir)
	}
	if err != nil {
		return fmt.Errorf("backup directory unavailable: %w", err)
	}
	if dev.Mode&unix.S_IFMT != unix.S_IFBLK || dir.Mode&unix.S_IFMT != unix.S_IFDIR || dir.Dev != dev.Rdev {
		return fmt.Errorf("backup destination is not on expected volume %s", id)
	}
	return nil
}

func (t Target) openOutput(path, dataDir string) (backupOutputDir, error) {
	if err := t.checkVolume(nil); err != nil {
		return backupOutputDir{}, err
	}
	dir, err := openBackupOutputDir(path, dataDir)
	if err != nil {
		return dir, err
	}
	if err = t.checkVolume(dir.File); err != nil {
		_ = dir.Close()
		return backupOutputDir{}, err
	}
	return dir, nil
}

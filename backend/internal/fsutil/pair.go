package fsutil

import (
	"errors"
	"os"
	"path/filepath"
)

func syncParent(path string) error {
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func stagePairFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		os.Remove(path)
	}
	return err
}

// RecoverPair runs under the store's exclusive writer lock or before loading.
// The second rename commits the pair. Until then keep the old first file.
func RecoverPair(first, second string) error {
	marker := first + ".rollback"
	info, err := os.Lstat(marker)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = os.Lstat(second + ".tmp"); err == nil {
		if info.Size() == 0 {
			if err = os.Remove(first); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if err = os.Rename(marker, first); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = syncParent(first); err != nil {
		return err
	}
	if err = os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncParent(first)
}

// WritePair publishes two nonempty JSON files in one directory. The caller
// serializes writes. A zero-length rollback marker denotes an absent first file.
func WritePair(first string, a []byte, second string, b []byte) error {
	if err := RecoverPair(first, second); err != nil {
		return err
	}
	for _, path := range []string{first, second} {
		tmp := path + ".tmp"
		if info, err := os.Lstat(tmp); err == nil && info.Mode().IsRegular() {
			if err = os.Remove(tmp); err != nil {
				return err
			}
		}
	}
	if err := stagePairFile(first+".tmp", a); err != nil {
		return err
	}
	defer os.Remove(first + ".tmp")
	if err := stagePairFile(second+".tmp", b); err != nil {
		return err
	}
	marker := first + ".rollback"
	err := os.Link(first, marker)
	if errors.Is(err, os.ErrNotExist) {
		err = stagePairFile(marker, nil)
	}
	if err != nil {
		os.Remove(second + ".tmp")
		return err
	}
	if err = syncParent(first); err == nil {
		err = os.Rename(first+".tmp", first)
	}
	if err == nil {
		err = syncParent(first)
	}
	if err == nil {
		err = os.Rename(second+".tmp", second)
	}
	if err != nil {
		recovery := RecoverPair(first, second)
		if recovery == nil {
			os.Remove(second + ".tmp")
		}
		return errors.Join(err, recovery)
	}
	// Both documents are committed. A leftover marker is harmless on reopen.
	if syncParent(first) == nil {
		_ = os.Remove(marker)
		_ = syncParent(first)
	}
	return nil
}

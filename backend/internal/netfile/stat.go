package netfile

import (
	"errors"
	"io/fs"
	"path/filepath"
	"sync"
	"time"

	"webkvm/internal/fsutil"
	"webkvm/internal/safego"

	"golang.org/x/sys/unix"
)

// Info describes the file system behind a path.
type Info struct {
	unix.Statfs_t
	Device uint64 // st_dev of the path
}

// Total is the size of the file system in bytes.
func (i Info) Total() uint64 { return i.Blocks * i.unit() }

// Free is what is left in bytes for those who are not root.
func (i Info) Free() uint64 { return i.Bavail * i.unit() }

func (i Info) unit() uint64 { return uint64(max(i.Bsize, 0)) } //nolint:gosec,unconvert // Bsize differs by platform

// Network reports whether it may depend on another machine or program.
func (i Info) Network() bool { return IsNetwork(int64(i.Type)) } //nolint:unconvert // Type differs by platform

// ErrNoAnswer means that the server behind a path does not answer.
var ErrNoAnswer = errors.New("the server does not answer")

// waitDown is how long the server of a path is waited for when the last time it
// did not answer, or the connection with it was broken.
const waitDown = 500 * time.Millisecond

var (
	asked safego.Group[Info]
	down  sync.Map // the paths of which nothing good is known
)

// The tests replace it.
var stat = func(path string) (i Info, err error) {
	if err = unix.Statfs(path, &i.Statfs_t); err == nil {
		i.Device = fsutil.DeviceID(path)
	}
	return i, err
}

// Stat describes the file system behind path. If that is on a server which is
// off, whoever asks the system is blocked until it is back: Stat gives up after
// wait, and at once while an earlier question about the same path is overdue.
func Stat(path string, wait time.Duration) (Info, error) {
	path = filepath.Clean(path)
	if _, ok := down.Load(path); ok {
		wait = min(wait, waitDown)
	}
	ask := stat
	i, err := asked.Ask(path, wait, func() (Info, error) {
		i, err := ask(path)
		if Answered(err) {
			down.Delete(path)
		} else {
			down.Store(path, nil)
		}
		return i, err
	})
	if errors.Is(err, safego.ErrNoAnswer) {
		down.Store(path, nil)
		err = ErrNoAnswer
	}
	return i, err
}

// Answered reports whether what Stat returned came from a server that works.
// That the path does not exist is an answer too.
func Answered(err error) bool {
	return err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, unix.ENOTDIR)
}

// Answers returns an error if the files below path cannot be used now because
// the server behind it does not answer or the connection with it broke.
func Answers(path string, wait time.Duration) error {
	if _, err := Stat(path, wait); !Answered(err) {
		return err
	}
	return nil
}

package backupstore

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sync"
	"time"

	"webkvm/internal/netfile"
	"webkvm/internal/sysutil"

	"golang.org/x/sys/unix"
)

// How long a share may take to be mounted and to answer. A run waits for a
// server that starts slowly; somebody looking at the panel does not.
const (
	shareWaitRun  = 2 * time.Minute
	shareWaitRead = 10 * time.Second
)

// UseTarget returns a target to read from: until release is called it cannot
// be edited or deleted. Its share, if it is one, is mounted and answers.
func (s *Store) UseTarget(id string) (t Target, release func(), err error) {
	mu := s.useLock(id)
	mu.RLock()
	t, ok := s.GetTarget(id)
	if ok {
		err = t.shareReady(shareWaitRead)
	} else {
		err = fmt.Errorf("%w: %q", ErrTargetNotFound, id)
	}
	if err != nil {
		mu.RUnlock()
		return Target{}, nil, err
	}
	return t, sync.OnceFunc(mu.RUnlock), nil
}

// LockTarget protects a target's files and chain catalog as one operation, and
// the target itself like UseTarget.
func (s *Store) LockTarget(id string) (unlock func()) {
	use := s.useLock(id)
	use.RLock()
	value, _ := s.targetIO.LoadOrStore(id, &sync.Mutex{})
	files := value.(*sync.Mutex)
	files.Lock()
	return func() {
		files.Unlock()
		use.RUnlock()
	}
}

// lockPatience is how long somebody at the panel waits for a run to end.
var lockPatience = 5 * time.Second

// TryLockTarget is LockTarget for those who cannot wait for hours: it gives up
// with ErrTargetBusy.
func (s *Store) TryLockTarget(id string) (unlock func(), err error) {
	use := s.useLock(id)
	use.RLock()
	value, _ := s.targetIO.LoadOrStore(id, &sync.Mutex{})
	files := value.(*sync.Mutex)
	for deadline := time.Now().Add(lockPatience); !files.TryLock(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			use.RUnlock()
			return nil, ErrTargetBusy
		}
	}
	return func() {
		files.Unlock()
		use.RUnlock()
	}, nil
}

// UseRun protects the run that a file belongs to from retention and from the
// panel while something reads it.
func (s *Store) UseRun(targetID, filename string) (release func(), err error) {
	return s.useRuns(targetID, "", []string{filename})
}

func (s *Store) useRuns(targetID, suffix string, filenames []string) (release func(), err error) {
	runs := map[string]bool{suffix: true}
	for _, name := range filenames {
		runs[runSuffixFromFilename(name)] = true
	}
	delete(runs, "")
	var held []func()
	release = func() {
		for _, done := range held {
			done()
		}
	}
	for run := range runs {
		done, err := s.markRun(targetID, run, func(n int) (int, bool) { return n + 1, n >= 0 }, func(n int) int { return n - 1 })
		if err != nil {
			release()
			return nil, err
		}
		held = append(held, done)
	}
	return release, nil
}

// claimRun is for deleting a run: nobody is reading it, nor starts to until done.
func (s *Store) claimRun(targetID, suffix string) (done func(), err error) {
	return s.markRun(targetID, suffix, func(n int) (int, bool) { return -1, n == 0 }, func(int) int { return 0 })
}

func (s *Store) runInUse(targetID, suffix string) bool {
	s.runUseMu.Lock()
	defer s.runUseMu.Unlock()
	return s.runUse[targetID+"/"+suffix] != 0
}

func (s *Store) markRun(targetID, suffix string, take func(int) (int, bool), leave func(int) int) (func(), error) {
	key := targetID + "/" + suffix
	s.runUseMu.Lock()
	defer s.runUseMu.Unlock()
	n, ok := take(s.runUse[key])
	if !ok {
		return nil, fmt.Errorf("%w: run %s is being read or deleted", ErrTargetBusy, suffix)
	}
	if s.runUse == nil {
		s.runUse = map[string]int{}
	}
	s.runUse[key] = n
	return sync.OnceFunc(func() {
		s.runUseMu.Lock()
		defer s.runUseMu.Unlock()
		if s.runUse[key] = leave(s.runUse[key]); s.runUse[key] == 0 {
			delete(s.runUse, key)
		}
	}), nil
}

// tryChangeTarget is for editing or deleting a target. It fails while anything
// uses it.
func (s *Store) tryChangeTarget(id string) (unlock func(), ok bool) {
	mu := s.useLock(id)
	return mu.Unlock, mu.TryLock()
}

func (s *Store) useLock(id string) *sync.RWMutex {
	value, _ := s.targetUse.LoadOrStore(id, &sync.RWMutex{})
	return value.(*sync.RWMutex)
}

// isRemote reports whether the path of a target is not one of this host.
func (t Target) isRemote() bool {
	return t.Type == TargetSFTP || t.Type == TargetS3 || t.Type == TargetPBS
}

// pathAnswers returns an error if a folder is on a server that does not answer:
// any other call about it would wait for the server.
func pathAnswers(path string) error {
	if !filepath.IsAbs(path) {
		return nil
	}
	if _, err := statShare(path, shareWaitRead); !netfile.Answered(err) {
		return fmt.Errorf("%w: %q: %w", ErrShareDown, path, err)
	}
	return nil
}

// shareReady makes sure that the NFS or SMB share of a target is mounted and
// answers. One that WebKVM mounts is mounted again: its server may have been
// off when this host started.
func (t Target) shareReady(wait time.Duration) error {
	if t.isRemote() {
		return nil
	}
	if t.Type != TargetNFS && t.Type != TargetSMB {
		return pathAnswers(t.Path)
	}
	deadline := time.Now().Add(wait)
	mounted, err := shareMounted(t.Path, wait)
	if err == nil && !mounted && t.isShare() && isSelfManagedMount(t.Path) {
		unit, uerr := mountUnitName(t.Path)
		if uerr != nil {
			return uerr
		}
		// systemd goes on with the mount if this stops waiting for it.
		if _, err = sysutil.DefaultRunner.RunWithTimeout("systemctl", time.Until(deadline), "start", unit); err == nil {
			mounted, err = shareMounted(t.Path, time.Until(deadline))
		} else if detail := mountFailureDetail(unit); detail != "" {
			err = errors.New(detail)
		}
	}
	switch {
	case err != nil:
		return fmt.Errorf("%w: %s at %q: %w", ErrShareDown, t.Type, t.Path, err)
	case !mounted:
		return fmt.Errorf("%w: mount %s at %q first", ErrShareDown, t.Type, t.Path)
	}
	return nil
}

// statShare describes the file system behind a path. The tests replace it.
var statShare = netfile.Stat

// shareMounted reports whether path is on a network file system.
func shareMounted(path string, wait time.Duration) (bool, error) {
	i, err := statShare(path, wait)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	switch uint32(i.Type) { //nolint:gosec // file system magic numbers are 32 bits
	case unix.NFS_SUPER_MAGIC, unix.SMB_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC:
		return err == nil, err
	}
	return false, err
}

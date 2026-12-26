// Package netfile is for files that may be on a network file system.
//
// Big ones are written from another process. When a process starts a program,
// the child first closes its copies of the files that the process has open.
// Closing one that is being written on NFS or SMB waits until the server has all
// its data, and Go stands still meanwhile: a slow NAS froze all of WebKVM for
// many seconds during a backup, and one that was switched off froze it until it
// came back.
//
// Any call about a file whose server is off blocks as well. Stat and Answers
// find that out without waiting for ever.
package netfile

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"webkvm/internal/fsutil"
	"webkvm/internal/safego"

	"golang.org/x/sys/unix"
)

// Arg is the argument that makes the webkvm binary run Main.
const Arg = "write-net-file"

const (
	piece = 1 << 20
	// The helper sends the data on often: little is left for the end, and the
	// progress that is shown is real.
	syncEvery = 64 << 20
)

// ErrStalled means that the server stopped taking data.
var ErrStalled = errors.New("the server of the share stopped answering")

// The tests replace these.
var (
	stallTimeout = 10 * time.Minute
	removeWait   = 20 * time.Second
	remove       = os.Remove
	helper       = func(args ...string) *exec.Cmd {
		return exec.Command("/proc/self/exe", append([]string{Arg}, args...)...)
	}
	onNetwork = func(path string) bool {
		i, err := Stat(path, time.Second)
		return !Answered(err) || i.Network()
	}
)

// IsNetwork reports whether a file system type (statfs f_type) may depend on
// another machine or program.
func IsNetwork(kind int64) bool {
	switch uint32(kind) { //nolint:gosec // these magic numbers are 32 bits
	case unix.NFS_SUPER_MAGIC, unix.SMB_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC,
		unix.FUSE_SUPER_MAGIC, unix.CEPH_SUPER_MAGIC, unix.V9FS_MAGIC, unix.AFS_SUPER_MAGIC:
		return true
	}
	return false
}

// NewWriter returns a writer for f, a file that was just created, and takes f
// over. Close reports every error of the file, also those that a server only
// tells at the end. On a local file system the writer is f itself.
func NewWriter(f *os.File) (io.WriteCloser, error) {
	if !onNetwork(fmt.Sprintf("/proc/self/fd/%d", f.Fd())) {
		return f, nil
	}
	defer f.Close()
	in, out, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer in.Close()
	_, _ = unix.FcntlInt(in.Fd(), unix.F_SETPIPE_SZ, piece)
	w := &writer{pipe: out, done: make(chan struct{})}
	cmd := helper()
	cmd.Stdin, cmd.ExtraFiles = in, []*os.File{f}
	stderr, err := cmd.StderrPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_ = out.Close()
		return nil, fmt.Errorf("start the writer of the share: %w", err)
	}
	w.kill = cmd.Process.Kill
	go func() {
		// A helper that fails says why and then may take minutes to exit,
		// because the system still tries to close the file.
		text, _ := bufio.NewReader(stderr).ReadString('\n')
		if text = strings.TrimSpace(text); text == "" {
			w.err = cmd.Wait()
			close(w.done)
			return
		}
		w.err = errors.New(text)
		close(w.done)
		_ = cmd.Wait()
	}()
	return w, nil
}

// Save writes src to f, a file that was just created, and closes it.
func Save(f *os.File, src io.Reader) (n int64, err error) {
	w, err := NewWriter(f)
	if err != nil {
		return 0, err
	}
	n, err = io.Copy(w, src)
	return n, errors.Join(err, w.Close())
}

// CopyFile copies a disk image like fsutil.CopyFileFast. It gives up when the
// server of either file has not answered for a long time.
func CopyFile(src, dst string) error {
	if !onNetwork(src) && !onNetwork(filepath.Dir(dst)) {
		return fsutil.CopyFileFast(src, dst)
	}
	var out bytes.Buffer
	cmd := helper(src, dst)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start the copy to the share: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ctx, cancel := While(context.Background(), src, filepath.Dir(dst))
	defer cancel()
	select {
	case err := <-done:
		if text := strings.TrimSpace(out.String()); err != nil && text != "" {
			return errors.New(text)
		}
		return err
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		return context.Cause(ctx)
	}
}

// While returns a context for commands that work with files. Those never give up
// when a server is off: the context ends, with ErrStalled as its cause, once the
// server of any of the paths has not answered for a long time.
func While(ctx context.Context, paths ...string) (context.Context, context.CancelFunc) {
	paths = slices.DeleteFunc(slices.Clone(paths), func(path string) bool { return !onNetwork(path) })
	if len(paths) == 0 {
		return context.WithCancel(ctx)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	limit := stallTimeout
	go func() {
		ticker := time.NewTicker(limit / 20)
		defer ticker.Stop()
		for answered := time.Now(); ; {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if !slices.ContainsFunc(paths, func(path string) bool { return Answers(path, limit/60) != nil }) {
				answered = time.Now()
			} else if time.Since(answered) >= limit {
				cancel(ErrStalled)
				return
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

var removing safego.Group[struct{}]

// Remove deletes a file. If its server does not answer it returns ErrNoAnswer,
// and the file goes away when the server is back.
func Remove(path string) error { return removeWith(remove, path) }

// RemoveAll is Remove for a folder with all it has inside.
func RemoveAll(path string) error { return removeWith(os.RemoveAll, path) }

func removeWith(f func(string) error, path string) error {
	_, err := removing.Ask(path, removeWait, func() (struct{}, error) { return struct{}{}, f(path) })
	if errors.Is(err, safego.ErrNoAnswer) {
		err = ErrNoAnswer
	}
	return err
}

type writer struct {
	pipe *os.File
	kill func() error
	done chan struct{}
	err  error // of the helper, once done is closed

	closing sync.Once
	stalled bool
}

func (w *writer) Write(p []byte) (n int, err error) {
	for len(p) > 0 && err == nil {
		var m int
		// One deadline per piece: only a server that takes nothing reaches it.
		if err = w.pipe.SetWriteDeadline(time.Now().Add(stallTimeout)); err == nil {
			m, err = w.pipe.Write(p[:min(len(p), piece)])
		}
		n, p = n+m, p[m:]
	}
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		w.stalled = true
		_ = w.kill()
		err = ErrStalled
	case errors.Is(err, unix.EPIPE):
		// The helper is gone and knows why.
		<-w.done
		if w.err != nil {
			err = w.err
		}
	}
	return n, err
}

func (w *writer) Close() (err error) {
	err = os.ErrClosed
	w.closing.Do(func() {
		_ = w.pipe.Close()
		if w.stalled {
			err = ErrStalled
			return
		}
		timer := time.NewTimer(stallTimeout)
		defer timer.Stop()
		select {
		case <-w.done:
			err = w.err
		case <-timer.C:
			_ = w.kill()
			err = ErrStalled
		}
	})
	return err
}

// Main is the helper process. Without arguments it writes its input to the file
// it was given as descriptor 3, and with two it copies one path to the other. It
// returns the exit code.
func Main(args []string) int {
	var err error
	if len(args) == 2 {
		err = fsutil.CopyFileFast(args[0], args[1])
	} else {
		err = save(os.NewFile(3, "output"), os.Stdin)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = os.Stdin.Close() // whoever is writing to it stops waiting
		return 1
	}
	return 0
}

func save(f *os.File, in io.Reader) error {
	if f == nil {
		return errors.New("no file to write")
	}
	buf := make([]byte, piece)
	for unsent := 0; ; {
		n, rerr := io.ReadFull(in, buf)
		if _, err := f.Write(buf[:n]); err != nil {
			return err
		}
		if unsent += n; unsent >= syncEvery {
			unsent = 0
			if err := f.Sync(); err != nil {
				return err
			}
		}
		if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	return errors.Join(f.Sync(), f.Close())
}

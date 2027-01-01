package netfile

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == Arg {
		os.Exit(Main(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// share makes the files of the test look like those of a network file system.
func share(t *testing.T, cmd func(...string) *exec.Cmd) {
	t.Helper()
	network, command, stall := onNetwork, helper, stallTimeout
	t.Cleanup(func() { onNetwork, helper, stallTimeout = network, command, stall })
	onNetwork = func(string) bool { return true }
	if cmd != nil {
		helper = cmd
	}
}

func create(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "archive"))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestLocalFilesAreWrittenDirectly(t *testing.T) {
	f := create(t)
	w, err := NewWriter(f)
	if err != nil || w != io.WriteCloser(f) {
		t.Fatalf("writer %T, %v", w, err)
	}
	_ = w.Close()
}

func TestHelperWritesTheWholeFile(t *testing.T) {
	share(t, nil)
	f := create(t)
	w, err := NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("x")); err == nil {
		t.Error("the file is still open in this process")
	}
	want := make([]byte, 3*piece+12345)
	_, _ = rand.Read(want)
	for i := 0; i < len(want); i += 700_000 {
		if _, err := w.Write(want[i:min(i+700_000, len(want))]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(f.Name()); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%d bytes written, want %d (%v)", len(got), len(want), err)
	}
}

func TestErrorsOfTheServerAreReported(t *testing.T) {
	share(t, nil)
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip(err)
	}
	w, err := NewWriter(full)
	if err != nil {
		t.Fatal(err)
	}
	// The writer may only find out at the end.
	_, werr := io.Copy(w, bytes.NewReader(make([]byte, 8*piece)))
	if err := errors.Join(werr, w.Close()); err == nil || !strings.Contains(err.Error(), "no space left") {
		t.Fatalf("got %v", err)
	}
}

func TestServerThatStopsAnswering(t *testing.T) {
	share(t, func(...string) *exec.Cmd { return exec.Command("sleep", "60") })
	stallTimeout = 200 * time.Millisecond
	started := time.Now()

	w, err := NewWriter(create(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(w, bytes.NewReader(make([]byte, 8*piece))); !errors.Is(err, ErrStalled) {
		t.Errorf("write: %v", err)
	}
	if err := w.Close(); !errors.Is(err, ErrStalled) {
		t.Errorf("close after a stalled write: %v", err)
	}

	if w, err = NewWriter(create(t)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); !errors.Is(err, ErrStalled) {
		t.Errorf("close: %v", err)
	}
	if d := time.Since(started); d > 10*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestErrorDoesNotWaitForTheHelperToExit(t *testing.T) {
	share(t, func(...string) *exec.Cmd {
		return exec.Command("sh", "-c", "echo input/output error >&2; exec sleep 60 <&-")
	})
	started := time.Now()
	n, err := Save(create(t), bytes.NewReader(make([]byte, 8*piece)))
	if err == nil || !strings.Contains(err.Error(), "input/output error") || n >= 8*piece {
		t.Errorf("wrote %d: %v", n, err)
	}
	if d := time.Since(started); d > 10*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestHelperThatDoesNotStart(t *testing.T) {
	share(t, func(...string) *exec.Cmd { return exec.Command(filepath.Join(t.TempDir(), "missing")) })
	if w, err := NewWriter(create(t)); err == nil {
		t.Fatalf("got %T", w)
	}
}

func TestCopyFile(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "disk"), filepath.Join(dir, "copy")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteAt([]byte("data"), 5*piece)
	_ = f.Truncate(9 * piece)
	_ = f.Close()
	want, _ := os.ReadFile(src)
	for _, network := range []bool{false, true} {
		t.Run("", func(t *testing.T) {
			if network {
				share(t, nil)
			}
			if err := CopyFile(src, dst); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, want) {
				t.Errorf("network %v: %d bytes, %v", network, len(got), err)
			}
			if err := CopyFile(src, dst); err == nil || !strings.Contains(err.Error(), "exists") {
				t.Errorf("network %v: overwrote the copy: %v", network, err)
			}
			_ = os.Remove(dst)
		})
	}
}

// serverThatGoesOff makes the questions about the paths that are off wait until
// back is called. The watches that a test started may still be asking when it
// ends, so the function that answers is only replaced once per process.
// fakeServer replaces what the system says of a path. The goroutine of While can
// still be asking when its test ends, so the variable is only written once.
func fakeServer(f func(string) (Info, error)) {
	fakeOnce.Do(func() {
		stat = func(path string) (Info, error) {
			if f := fakeStat.Load(); f != nil {
				return (*f)(path)
			}
			return realStat(path)
		}
	})
	if f == nil {
		fakeStat.Store(nil)
		return
	}
	fakeStat.Store(&f)
}

func serverThatGoesOff(t *testing.T, isOff func(path string) bool) (back func()) {
	t.Helper()
	on := make(chan struct{})
	fakeServer(func(path string) (Info, error) {
		if isOff(path) {
			<-on
		}
		return Info{}, nil
	})
	return func() { fakeServer(nil); close(on) }
}

var (
	fakeOnce sync.Once
	fakeStat atomic.Pointer[func(string) (Info, error)]
	realStat = stat
)

func TestCopyGivesUpOnlyIfTheServerIsOff(t *testing.T) {
	share(t, func(...string) *exec.Cmd { return exec.Command("sleep", "0.6") })
	stallTimeout = 200 * time.Millisecond
	var off atomic.Bool
	back := serverThatGoesOff(t, func(string) bool { return off.Load() })
	defer back()
	src := filepath.Join(t.TempDir(), "disk")
	if err := CopyFile(src, filepath.Join(t.TempDir(), "copy")); err != nil {
		t.Errorf("a slow copy: %v", err)
	}

	off.Store(true)
	helper = func(...string) *exec.Cmd { return exec.Command("sleep", "60") }
	started := time.Now()
	if err := CopyFile(src, filepath.Join(t.TempDir(), "copy")); !errors.Is(err, ErrStalled) {
		t.Errorf("got %v", err)
	}
	if d := time.Since(started); d > 10*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestWhile(t *testing.T) {
	ctx, cancel := While(t.Context(), t.TempDir())
	if cancel(); ctx.Err() == nil {
		t.Error("cancelling it does nothing")
	}
	share(t, nil)
	stallTimeout = 50 * time.Millisecond
	back := serverThatGoesOff(t, func(path string) bool { return path == "/mnt/off" })
	defer back()
	ctx, cancel = While(t.Context(), "/mnt/on")
	defer cancel()
	select {
	case <-ctx.Done():
		t.Error("ended although the server answers")
	case <-time.After(4 * stallTimeout):
	}
	ctx, cancel = While(t.Context(), "/mnt/on", "/mnt/off")
	defer cancel()
	select {
	case <-ctx.Done():
		if !errors.Is(context.Cause(ctx), ErrStalled) {
			t.Errorf("cause: %v", context.Cause(ctx))
		}
	case <-time.After(10 * time.Second):
		t.Error("still waiting for a server that is off")
	}
}

func TestRemove(t *testing.T) {
	path := create(t).Name()
	if err := Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := Remove(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file that is gone: %v", err)
	}
	wait, before, back := removeWait, remove, make(chan struct{})
	t.Cleanup(func() { removeWait, remove = wait, before; close(back) })
	removeWait = 20 * time.Millisecond
	remove = func(string) error { <-back; return nil }
	if err := Remove("/mnt/off/file"); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("a server that is off: %v", err)
	}
}

func TestSaveReportsBothSides(t *testing.T) {
	broken := io.MultiReader(strings.NewReader("half"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if n, err := Save(create(t), broken); n != 4 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("source that breaks: %d, %v", n, err)
	}
	share(t, nil)
	if n, err := Save(create(t), strings.NewReader("whole")); n != 5 || err != nil {
		t.Errorf("got %d, %v", n, err)
	}
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip(err)
	}
	if _, err := Save(full, strings.NewReader("little")); err == nil {
		t.Error("the error of closing the file was lost")
	}
}

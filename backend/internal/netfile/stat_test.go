package netfile

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestStat(t *testing.T) {
	dir := t.TempDir()
	i, err := Stat(dir, time.Second)
	if err != nil || i.Total() == 0 || i.Free() > i.Total() || i.Device == 0 || i.Network() {
		t.Errorf("%+v, %v", i, err)
	}
	if err := Answers(filepath.Join(dir, "missing"), time.Second); err != nil {
		t.Errorf("a missing folder has a server that answers: %v", err)
	}
}

func TestAnswers(t *testing.T) {
	before := stat
	t.Cleanup(func() { stat = before })
	for _, c := range []struct {
		err  error
		down bool
	}{{nil, false}, {unix.ENOENT, false}, {unix.EACCES, false}, {unix.ENOTDIR, false}, {unix.EIO, true}, {unix.ESTALE, true}, {unix.EHOSTDOWN, true}, {unix.ENOTCONN, true}} {
		stat = func(string) (Info, error) { return Info{}, c.err }
		if err := Answers("/mnt/nas", time.Second); (err != nil) != c.down {
			t.Errorf("%v: %v", c.err, err)
		}
	}
}

func TestAnswersWithTheServerOff(t *testing.T) {
	before := stat
	t.Cleanup(func() { stat = before })
	back := make(chan struct{})
	stat = func(string) (Info, error) { <-back; return Info{}, nil }
	if err := Answers("/mnt/off/", 20*time.Millisecond); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("got %v", err)
	}
	close(back)
	for start := time.Now(); Answers("/mnt/off", time.Minute) != nil; time.Sleep(time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatal("the server is back and it is still given up")
		}
	}

	// A server that failed last time is not waited for so long again.
	stat = func(string) (Info, error) { return Info{}, unix.EHOSTDOWN }
	if err := Answers("/mnt/off", time.Minute); !errors.Is(err, unix.EHOSTDOWN) {
		t.Errorf("got %v", err)
	}
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	stat = func(string) (Info, error) { <-hang; return Info{}, nil }
	start := time.Now()
	if err := Answers("/mnt/off", time.Minute); !errors.Is(err, ErrNoAnswer) || time.Since(start) > 10*time.Second {
		t.Errorf("got %v after %s", err, time.Since(start))
	}
}

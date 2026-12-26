package safego

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAsk(t *testing.T) {
	var g Group[int]
	if v, err := g.Ask("a", time.Second, func() (int, error) { return 7, nil }); v != 7 || err != nil {
		t.Errorf("got %d, %v", v, err)
	}
	broken := errors.New("broken")
	if _, err := g.Ask("a", time.Second, func() (int, error) { return 0, broken }); !errors.Is(err, broken) {
		t.Errorf("got %v", err)
	}
	if _, err := g.Ask("a", time.Second, func() (int, error) { panic("simulated") }); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("a question that panics: %v", err)
	}
}

func TestAskWithoutAnswer(t *testing.T) {
	var (
		g     Group[int]
		asked atomic.Int32
		all   sync.WaitGroup
	)
	back := make(chan struct{})
	ask := func() (int, error) {
		return g.Ask("dead", 100*time.Millisecond, func() (int, error) {
			asked.Add(1)
			<-back
			return 1, nil
		})
	}
	started := time.Now()
	for range 20 {
		all.Add(1)
		go func() {
			defer all.Done()
			if _, err := ask(); !errors.Is(err, ErrNoAnswer) {
				t.Errorf("got %v", err)
			}
		}()
	}
	all.Wait()
	late := time.Now()
	if _, err := ask(); !errors.Is(err, ErrNoAnswer) || time.Since(late) > 50*time.Millisecond {
		t.Errorf("an overdue question is waited for again: %v in %s", err, time.Since(late))
	}
	if n, d := asked.Load(), time.Since(started); n != 1 || d > 5*time.Second {
		t.Errorf("asked %d times in %s", n, d)
	}
	if v, err := g.Ask("other", time.Second, func() (int, error) { return 2, nil }); v != 2 || err != nil {
		t.Errorf("another question waits too: %d, %v", v, err)
	}
	close(back)
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		if v, err := ask(); err == nil && v == 1 {
			break
		} else if time.Since(start) > 5*time.Second {
			t.Fatalf("still without answer: %v", err)
		}
	}
}

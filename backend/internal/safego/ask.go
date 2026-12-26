package safego

import (
	"errors"
	"sync"
	"time"
)

// ErrNoAnswer is what Ask returns when it stops waiting.
var ErrNoAnswer = errors.New("no answer in time")

// Group is for questions that may never be answered, such as those about a file
// of a server that is off: whoever asks is blocked until it is back. Each one is
// asked in a goroutine of its own and only once at a time. The zero value is
// ready to use.
type Group[T any] struct {
	pending sync.Map // key -> *question[T]
}

type question[T any] struct {
	asked time.Time
	done  chan struct{}
	value T
	err   error
}

// Ask returns what f returns, or what the call in progress for the same key
// does. The wait counts from when that call began: once one is overdue, those
// that ask the same fail at once.
func (g *Group[T]) Ask(key string, wait time.Duration, f func() (T, error)) (T, error) {
	q := &question[T]{asked: time.Now(), done: make(chan struct{}), err: ErrNoAnswer}
	if earlier, ok := g.pending.LoadOrStore(key, q); ok {
		q = earlier.(*question[T])
	} else {
		go func() {
			defer close(q.done)
			defer g.pending.Delete(key)
			defer Recover("ask")
			q.value, q.err = f()
		}()
	}
	timer := time.NewTimer(wait - time.Since(q.asked))
	defer timer.Stop()
	select {
	case <-q.done:
		return q.value, q.err
	case <-timer.C:
		var none T
		return none, ErrNoAnswer
	}
}

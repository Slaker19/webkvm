package api

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func makeLimitCheck(pool string, addGB, limitGB int64) func(map[string]int64) error {
	return func(existing map[string]int64) error {
		if existing[pool]+addGB > limitGB {
			return fmt.Errorf("quota exceeded on %s: existing=%d add=%d limit=%d", pool, existing[pool], addGB, limitGB)
		}
		return nil
	}
}

func TestQuotaReservationConcurrent(t *testing.T) {
	q := newQuotaReservations()

	const workers = 2
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, workers)
	ids := make([]string, workers)

	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			id, err := q.Reserve(
				"alice",
				map[string]int64{"default": 8},
				makeLimitCheck("default", 8, 10),
				time.Minute,
			)
			ids[idx] = id
			errs[idx] = err
		}(i)
	}

	close(start)
	wg.Wait()

	var okCount, errCount int
	for i := range workers {
		if errs[i] == nil {
			okCount++
			if ids[i] == "" {
				t.Fatalf("expected non-empty reservation id for successful reserve")
			}
		} else {
			errCount++
		}
	}

	if okCount != 1 || errCount != 1 {
		t.Fatalf("expected 1 success and 1 error, got ok=%d err=%d (errs=%v)", okCount, errCount, errs)
	}

	usage := q.Usage("alice")
	if usage["default"] != 8 {
		t.Fatalf("expected usage[default]=8, got %d", usage["default"])
	}
}

func TestQuotaReservationReleaseAllowsNext(t *testing.T) {
	q := newQuotaReservations()

	id1, err := q.Reserve("alice", map[string]int64{"default": 8}, makeLimitCheck("default", 8, 10), time.Minute)
	if err != nil {
		t.Fatalf("first reserve failed: %v", err)
	}

	if _, err := q.Reserve("alice", map[string]int64{"default": 8}, makeLimitCheck("default", 8, 10), time.Minute); err == nil {
		t.Fatalf("expected second reserve to fail while first is active")
	}

	q.Release(id1)

	id2, err := q.Reserve("alice", map[string]int64{"default": 8}, makeLimitCheck("default", 8, 10), time.Minute)
	if err != nil {
		t.Fatalf("reserve after release failed: %v", err)
	}
	if id2 == "" || id2 == id1 {
		t.Fatalf("expected distinct non-empty id after release, got %q", id2)
	}
}

func TestQuotaReservationUsageIgnoresExpired(t *testing.T) {
	q := newQuotaReservations()

	if _, err := q.Reserve("alice", map[string]int64{"default": 5}, nil, -time.Second); err != nil {
		t.Fatalf("reserve with negative ttl failed: %v", err)
	}
	if got := q.Usage("alice"); len(got) != 0 {
		t.Fatalf("expected expired reservation to be ignored in Usage, got %v", got)
	}

	if _, err := q.Reserve("alice", map[string]int64{"default": 4}, nil, time.Minute); err != nil {
		t.Fatalf("reserve with positive ttl failed: %v", err)
	}
	if got := q.Usage("alice"); got["default"] != 4 {
		t.Fatalf("expected active usage=4, got %v", got)
	}

	future := time.Now().Add(2 * time.Minute)
	q.Cleanup(future)
	q.Cleanup(future) // idempotent

	if got := q.Usage("alice"); len(got) != 0 {
		t.Fatalf("expected usage to be empty after Cleanup, got %v", got)
	}
}

func TestQuotaReservationCheckReceivesActiveSum(t *testing.T) {
	q := newQuotaReservations()

	if _, err := q.Reserve("alice", map[string]int64{"default": 6}, makeLimitCheck("default", 6, 10), time.Minute); err != nil {
		t.Fatalf("first reserve failed: %v", err)
	}

	var seenExisting int64
	_, err := q.Reserve("alice", map[string]int64{"default": 6}, func(existing map[string]int64) error {
		seenExisting = existing["default"]
		if existing["default"]+6 > 10 {
			return errors.New("limit exceeded")
		}
		return nil
	}, time.Minute)
	if err == nil {
		t.Fatalf("expected second reserve to fail")
	}
	if seenExisting != 6 {
		t.Fatalf("expected check to receive existing=6, got %d", seenExisting)
	}
	if got := q.Usage("alice")["default"]; got != 6 {
		t.Fatalf("expected failed reserve not to change usage (want 6, got %d)", got)
	}
}

func TestQuotaReservationReleaseUnknownID(t *testing.T) {
	q := newQuotaReservations()
	q.Release("does-not-exist")
}

func TestQuotaReservationIgnoresNonPositiveValues(t *testing.T) {
	q := newQuotaReservations()
	_, err := q.Reserve("alice", map[string]int64{
		"default": 5,
		"zero":    0,
		"neg":     -3,
	}, nil, time.Minute)
	if err != nil {
		t.Fatalf("reserve failed: %v", err)
	}

	got := q.Usage("alice")
	if got["default"] != 5 {
		t.Fatalf("expected default=5, got %d", got["default"])
	}
	if _, ok := got["zero"]; ok {
		t.Fatalf("expected zero pool to be ignored, got %v", got)
	}
	if _, ok := got["neg"]; ok {
		t.Fatalf("expected negative pool to be ignored, got %v", got)
	}
}

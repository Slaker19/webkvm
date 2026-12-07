package api

import (
	"strconv"
	"sync"
	"time"
)

type reservation struct {
	Owner   string
	ByPool  map[string]int64
	Expires time.Time
}

// quotaReservations tracks in-flight disk reservations in memory to prevent TOCTOU quota overruns.
// It is intentionally non-persistent: any reservation lost on restart is harmless because disk usage is recomputed from libvirt.
type quotaReservations struct {
	mu      sync.Mutex
	entries map[string]reservation
	nextID  uint64
}

func newQuotaReservations() *quotaReservations {
	return &quotaReservations{
		entries: make(map[string]reservation),
	}
}

func (q *quotaReservations) Reserve(
	username string,
	byPool map[string]int64,
	check func(existing map[string]int64) error,
	ttl time.Duration,
) (string, error) {
	// The lock is held across check on purpose: that is what makes the
	// check plus reserve atomic, so two creations cannot both pass against
	// the same usage. check queries libvirt, so creations serialize; at the
	// scale this panel targets that is the price of a correct quota.
	q.mu.Lock()
	defer q.mu.Unlock()

	now := time.Now()
	q.cleanupLocked(now)

	existing := q.usageLocked(username, now)
	if check != nil {
		if err := check(existing); err != nil {
			return "", err
		}
	}

	filtered := make(map[string]int64, len(byPool))
	for pool, gb := range byPool {
		if gb > 0 {
			filtered[pool] = gb
		}
	}

	q.nextID++
	id := "res-" + strconv.FormatUint(q.nextID, 10)
	q.entries[id] = reservation{
		Owner:   username,
		ByPool:  filtered,
		Expires: now.Add(ttl),
	}
	return id, nil
}

func (q *quotaReservations) Release(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.entries, id)
}

func (q *quotaReservations) Usage(username string) map[string]int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.usageLocked(username, time.Now())
}

func (q *quotaReservations) Cleanup(now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.cleanupLocked(now)
}

func (q *quotaReservations) usageLocked(username string, now time.Time) map[string]int64 {
	out := make(map[string]int64)
	for _, r := range q.entries {
		if r.Owner != username || !r.Expires.After(now) {
			continue
		}
		for pool, gb := range r.ByPool {
			out[pool] += gb
		}
	}
	return out
}

func (q *quotaReservations) cleanupLocked(now time.Time) {
	for id, r := range q.entries {
		if !r.Expires.After(now) {
			delete(q.entries, id)
		}
	}
}

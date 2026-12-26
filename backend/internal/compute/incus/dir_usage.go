package incus

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"webkvm/internal/safego"
)

// A dir pool's real content has to be measured: Incus reports a null usage
// per volume and returns the host filesystem's numbers for the pool, which
// would show another pool's files as this one's. Walking the pool directory
// gives the same "pool contents" figure the libvirt pools compute by summing
// their volumes.
//
// The walk is bounded and cached: pool listing happens on page loads, metrics
// scrapes and status calls, and a multi-gigabyte tree must not block them.

const (
	dirUsageTTL      = 60 * time.Second
	dirUsageBudget   = 5 * time.Second
	dirUsageMaxItems = 3_000_000
)

var errDirUsageBudget = errors.New("dir usage walk budget exhausted")

type dirUsageEntry struct {
	bytes int64
	at    time.Time
}

var dirUsageCache = struct {
	sync.Mutex
	m map[string]dirUsageEntry
}{m: map[string]dirUsageEntry{}}

// dirUsageBytes returns the bytes stored under root, or ok=false when the
// walk cannot finish inside the budget (the caller must then keep the pool
// "usage unknown" rather than publish a partial number).
func dirUsageBytes(root string) (int64, bool) {
	if root == "" || filepath.Clean(root) == "/" {
		return 0, false
	}
	dirUsageCache.Lock()
	if e, ok := dirUsageCache.m[root]; ok && time.Since(e.at) < dirUsageTTL {
		dirUsageCache.Unlock()
		return e.bytes, true
	}
	dirUsageCache.Unlock()

	// The walk cannot stop itself while a file of a share does not answer.
	bytes, err := dirUsageWalks.Ask(root, dirUsageBudget+time.Second, func() (int64, error) {
		// A pool whose directory is gone (a disk that failed to mount) must not
		// report "0 B used" as a fact.
		if _, err := os.Stat(root); err != nil {
			return 0, err
		}
		bytes, ok := walkDirBytes(root, dirUsageBudget, dirUsageMaxItems)
		if !ok {
			return 0, errDirUsageBudget
		}
		dirUsageCache.Lock()
		dirUsageCache.m[root] = dirUsageEntry{bytes: bytes, at: time.Now()}
		dirUsageCache.Unlock()
		return bytes, nil
	})
	return bytes, err == nil
}

var dirUsageWalks safego.Group[int64]

func walkDirBytes(root string, budget time.Duration, maxItems int) (int64, bool) {
	deadline := time.Now().Add(budget)
	var total int64
	items := 0
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			// An unreadable entry does not invalidate the rest of the tree.
			return nil
		}
		items++
		if items > maxItems {
			return errDirUsageBudget
		}
		if items%256 == 0 && time.Now().After(deadline) {
			return errDirUsageBudget
		}
		if d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				total += info.Size()
			}
		}
		return nil
	})
	if err != nil {
		return 0, false
	}
	return total, true
}

// forgetDirUsage drops a cached size, used when the caller knows the pool
// changed (a pool was created or its path moved).
func forgetDirUsage(root string) {
	dirUsageCache.Lock()
	delete(dirUsageCache.m, root)
	dirUsageCache.Unlock()
}

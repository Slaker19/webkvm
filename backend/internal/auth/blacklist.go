package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// TokenBlacklist denies revoked tokens until their original expiry. Persistent
// instances read the legacy revoked.json snapshot and store new revocations
// as individual records in revoked.json.d. Each record is replaced atomically
// and corrupt records are quarantined without losing other revocations.
//
// Persistence guarantees:
//   - Atomic writes: every record is written to `<key>.json.tmp` (0600),
//     fsync'ed, renamed over the target and the directory fsync'ed before
//     success is returned. A crash or kernel panic can therefore only ever
//     leave either the previous valid record or the new one.
//   - Fail-open with evidence: if a record is unreadable or corrupt, we move
//     it aside to `<name>.corrupt-<unixnano>` (never silently destroyed) and
//     continue, exactly like the users store treats corrupt users.json.
//   - Failed writes stay revoked in memory and are retried by the cleanup
//     loop and at shutdown.
//
// Entries auto-expire when the original token would have expired anyway,
// so the map never grows unbounded for a steady-state user count.
type TokenBlacklist struct {
	mu      sync.RWMutex // entries writes also require writeMu; readers take only mu
	entries map[string]time.Time

	writeMu sync.Mutex // serializes writers, expiry cleanup and persistence retries
	dir     string
	ready   bool
	pending map[string]struct{}

	closeOnce sync.Once
	stop      chan struct{}
	done      chan struct{}
}

func NewTokenBlacklist() *TokenBlacklist {
	return NewTokenBlacklistWithPath("")
}

// NewTokenBlacklistWithPath loads cached revocations and starts expiry cleanup.
// As before, unreadable or corrupt files are logged and do not abort startup.
func NewTokenBlacklistWithPath(path string) *TokenBlacklist {
	b := &TokenBlacklist{
		entries: make(map[string]time.Time),
		pending: make(map[string]struct{}),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	if path != "" {
		b.dir = path + ".d"
		b.load(path)
	}
	go b.gc()
	return b
}

// Version 1 snapshot, read for upgrades.
type revokedFile struct {
	Version int                  `json:"version"`
	Entries map[string]time.Time `json:"entries"`
}

const revokedFileVersion = 1

type revokedEntry struct {
	Key       string    `json:"key"`
	ExpiresAt time.Time `json:"expires_at"`
}

func readRevocations(path string, dst any) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Error("revocations_read_failed", "path", path, "err", err)
		}
		return false
	}
	if err := json.Unmarshal(data, dst); err != nil {
		quarantineRevocations(path)
		return false
	}
	return true
}

func quarantineRevocations(path string) {
	backup := fmt.Sprintf("%s.corrupt-%d", path, time.Now().UnixNano())
	if err := os.Rename(path, backup); err != nil {
		slog.Error("revocations_quarantine_failed", "path", path, "err", err)
	} else {
		slog.Warn("revocations_corrupt_moved_aside", "path", path, "backup", backup)
	}
}

func (b *TokenBlacklist) load(path string) {
	var snapshot revokedFile
	if readRevocations(path, &snapshot) {
		if snapshot.Version != revokedFileVersion {
			quarantineRevocations(path)
		} else {
			now := time.Now()
			for key, expiry := range snapshot.Entries {
				if now.Before(expiry) {
					b.entries[key] = expiry
				}
			}
		}
	}

	files, err := os.ReadDir(b.dir)
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Error("revocations_dir_read_failed", "path", b.dir, "err", err)
		}
		return
	}
	for _, file := range files {
		name := file.Name()
		if !file.Type().IsRegular() || filepath.Ext(name) != ".json" {
			continue
		}
		path := filepath.Join(b.dir, name)
		var entry revokedEntry
		if !readRevocations(path, &entry) {
			continue
		}
		if filepath.Base(b.entryPath(entry.Key)) != name || entry.ExpiresAt.IsZero() {
			quarantineRevocations(path)
			continue
		}
		if entry.ExpiresAt.After(b.entries[entry.Key]) {
			b.entries[entry.Key] = entry.ExpiresAt
		}
	}
}

func (b *TokenBlacklist) entryPath(key string) string {
	return filepath.Join(b.dir, hashToken(key)+".json")
}

// syncRevocationDir fsyncs a directory so a rename inside it is durable.
func syncRevocationDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// persist writes exactly one entry. Caller holds writeMu, but not mu.
func (b *TokenBlacklist) persist(key string, expiry time.Time) error {
	if !b.ready {
		if err := os.MkdirAll(b.dir, 0700); err != nil {
			return err
		}
		if err := syncRevocationDir(filepath.Dir(b.dir)); err != nil {
			return err
		}
		b.ready = true
	}

	data, err := json.Marshal(revokedEntry{Key: key, ExpiresAt: expiry})
	if err != nil {
		return err
	}
	path := b.entryPath(key)
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncRevocationDir(b.dir)
}

// save persists one entry and queues it for retry when the write fails.
func (b *TokenBlacklist) save(key string, expiry time.Time) error {
	err := b.persist(key, expiry)
	if err != nil {
		b.ready = false // recheck the directory on retry
		b.pending[key] = struct{}{}
		slog.Warn("revocation_save_failed", "path", b.dir, "err", err)
		return err
	}
	delete(b.pending, key)
	// A recovered store must not wait for the cleanup tick to persist
	// revocations whose earlier write failed.
	now := time.Now()
	for pendingKey := range b.pending {
		if expiry, ok := b.entries[pendingKey]; ok && now.Before(expiry) {
			if perr := b.persist(pendingKey, expiry); perr == nil {
				delete(b.pending, pendingKey)
			}
		} else {
			delete(b.pending, pendingKey)
		}
	}
	return nil
}

// Revoke publishes the revocation in memory before persisting it, so a failed
// write never lets a revoked token work again. Failed writes are retried by
// the cleanup loop and at shutdown; callers get the persistence error so they
// can surface it (logout/refresh refuse to succeed on a non-durable revoke).
func (b *TokenBlacklist) Revoke(jti, tokenStr string, expiresAt time.Time) error {
	key := jti
	if key == "" {
		key = hashToken(tokenStr)
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if !time.Now().Before(expiresAt) || !expiresAt.After(b.entries[key]) {
		return nil
	}
	b.mu.Lock()
	b.entries[key] = expiresAt
	b.mu.Unlock()
	if b.dir == "" {
		return nil
	}
	return b.save(key, expiresAt)
}

func (b *TokenBlacklist) IsRevoked(jti, tokenStr string) bool {
	key := jti
	if key == "" {
		key = hashToken(tokenStr)
	}
	b.mu.RLock()
	expiry := b.entries[key]
	b.mu.RUnlock()
	return time.Now().Before(expiry)
}

// Close stops the cleanup goroutine and retries pending revocations.
func (b *TokenBlacklist) Close() {
	b.closeOnce.Do(func() {
		close(b.stop)
		<-b.done
		b.writeMu.Lock()
		defer b.writeMu.Unlock()
		b.retryPending(time.Now())
	})
}

func (b *TokenBlacklist) retryPending(now time.Time) {
	for key := range b.pending {
		if expiry := b.entries[key]; now.Before(expiry) {
			_ = b.save(key, expiry)
		} else {
			delete(b.pending, key)
		}
	}
}

func (b *TokenBlacklist) cleanup(now time.Time) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	// A stable view for writers; authentication readers can still run.
	for key, expiry := range b.entries {
		if now.Before(expiry) {
			continue
		}
		if b.dir != "" {
			if err := os.Remove(b.entryPath(key)); err != nil && !os.IsNotExist(err) {
				slog.Warn("revocation_remove_failed", "path", b.dir, "err", err)
			}
		}
		b.mu.Lock()
		delete(b.entries, key)
		b.mu.Unlock()
	}
	b.retryPending(now)
}

func (b *TokenBlacklist) gc() {
	defer close(b.done)
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-b.stop:
			return
		case now := <-t.C:
			b.cleanup(now)
		}
	}
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

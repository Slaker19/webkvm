package auth

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Both the legacy snapshot and new records must survive a restart.
func TestBlacklistPersistsAcrossInstances(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "revoked.json")
	if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"version":1,"entries":{"legacy":%q}}`, time.Now().Add(time.Hour).Format(time.RFC3339Nano))), 0600); err != nil {
		t.Fatal(err)
	}
	bl := NewTokenBlacklistWithPath(path)
	defer bl.Close()
	bl.Revoke("jti-abc", "", time.Now().Add(1*time.Hour))
	if !bl.IsRevoked("jti-abc", "") {
		t.Fatalf("just-revoked token reports not revoked")
	}
	first, err := os.Stat(bl.entryPath("jti-abc"))
	if err != nil {
		t.Fatal(err)
	}
	bl.Revoke("jti-def", "", time.Now().Add(time.Hour))
	after, err := os.Stat(bl.entryPath("jti-abc"))
	if err != nil || !os.SameFile(first, after) {
		t.Fatalf("unrelated revocation replaced its record: %v", err)
	}
	bl2 := NewTokenBlacklistWithPath(path)
	defer bl2.Close()
	for _, key := range []string{"legacy", "jti-abc", "jti-def"} {
		if !bl2.IsRevoked(key, "") {
			t.Fatalf("revocation lost on restart: %s", key)
		}
	}
}

// Entradas expiradas NO reviven al cargar.
func TestBlacklistCleanupRemovesExpiredRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "revoked.json")
	bl := NewTokenBlacklistWithPath(path)
	defer bl.Close()
	expiry := time.Now().Add(time.Hour)
	bl.Revoke("old", "", expiry)
	bl.cleanup(expiry)
	bl2 := NewTokenBlacklistWithPath(path)
	defer bl2.Close()
	if bl2.IsRevoked("old", "") {
		t.Fatal("cleanup did not remove the expired record from disk")
	}
}

func readTmpFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return b
}

// Corrupción → fail-open, custodia .corrupt-<ts>, sin abortar arranque.
func TestBlacklistCorruptFileQuarantined(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "revoked.json")
	if err := os.WriteFile(path, []byte("{not valid json!!!"), 0600); err != nil {
		t.Fatal(err)
	}
	bl := NewTokenBlacklistWithPath(path)
	defer bl.Close()
	if bl.IsRevoked("anything", "") {
		t.Fatalf("corrupt file must load as empty set")
	}
	entries, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one .corrupt-* backup, got err=%v n=%d", err, len(entries))
	}
	if len(readTmpFile(t, entries[0])) == 0 {
		t.Fatalf("quarantined copy is empty")
	}
	bl.Revoke("again", "", time.Now().Add(time.Hour))
	bl2 := NewTokenBlacklistWithPath(path)
	defer bl2.Close()
	if !bl2.IsRevoked("again", "") {
		t.Fatalf("blacklist did not recover after corruption")
	}
	after, _ := filepath.Glob(path + ".corrupt-*")
	if len(after) != 1 || after[0] != entries[0] {
		t.Fatalf("original corrupt backup changed: %v -> %v", entries, after)
	}
}

// Atomicidad: sin .tmp residual y permisos 0600.
func TestBlacklistSaveIsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "revoked.json")
	bl := NewTokenBlacklistWithPath(path)
	defer bl.Close()
	bl.Revoke("x1", "", time.Now().Add(time.Hour))
	if _, err := os.Stat(bl.entryPath("x1") + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("tmp file left behind after save")
	}
	fi, statErr := os.Stat(bl.entryPath("x1"))
	if statErr != nil {
		t.Fatalf("revocation record missing: %v", statErr)
	}
	if fi.Mode().Perm() != 0600 {
		t.Fatalf("perms = %v, want 0600", fi.Mode().Perm())
	}
}

// Close idempotente.
func TestBlacklistCloseIdempotent(t *testing.T) {
	bl := NewTokenBlacklistWithPath(filepath.Join(t.TempDir(), "revoked.json"))
	bl.Close()
	bl.Close()
}

// Concurrent revocations all survive a restart.
func TestBlacklistConcurrentRevocations(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "revoked.json")
	bl := NewTokenBlacklistWithPath(path)
	defer bl.Close()
	const n = 100
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			bl.Revoke(fmt.Sprintf("c%d", i), "", time.Now().Add(time.Hour))
		}(i)
	}
	wg.Wait()
	bl2 := NewTokenBlacklistWithPath(path)
	defer bl2.Close()
	for i := 0; i < n; i++ {
		k := fmt.Sprintf("c%d", i)
		if !bl2.IsRevoked(k, "") {
			t.Fatalf("revoked key %s lost across persist", k)
		}
	}
}

// Lectores concurrentes durante 50 revocations: sin deadlock ni carreras
// (el race detector corrobora).
func TestBlacklistReadersDuringWrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "revoked.json")
	bl := NewTokenBlacklistWithPath(path)
	defer bl.Close()

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			bl.Revoke(fmt.Sprintf("w%d", i), "", time.Now().Add(2*time.Minute))
		}(i)
	}
	var readers sync.WaitGroup
	stop := make(chan struct{})
	for r := 0; r < 4; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for i := 0; i < 300; i++ {
				select {
				case <-stop:
					return
				default:
				}
				_ = bl.IsRevoked("nope", "")
			}
		}()
	}
	wg.Wait()
	close(stop)
	readers.Wait()
}

// Compatible: blacklist sin path funciona solo en memoria.
func TestBlacklistNoPathWorks(t *testing.T) {
	bl := NewTokenBlacklist()
	defer bl.Close()
	bl.Revoke("x", "", time.Now().Add(time.Hour))
	if !bl.IsRevoked("x", "") {
		t.Fatalf("in-memory revocation lost")
	}
}

func TestBlacklistRetriesFailedPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "revoked.json")
	bl := NewTokenBlacklistWithPath(path)
	defer bl.Close()
	// A file at the record-directory path makes the first write fail.
	if err := os.WriteFile(path+".d", nil, 0600); err != nil {
		t.Fatal(err)
	}
	bl.Revoke("retry", "", time.Now().Add(time.Hour))
	if !bl.IsRevoked("retry", "") {
		t.Fatal("failed write bypassed in-memory revocation")
	}
	if err := os.Remove(path + ".d"); err != nil {
		t.Fatal(err)
	}
	bl.Close()
	again := NewTokenBlacklistWithPath(path)
	defer again.Close()
	if !again.IsRevoked("retry", "") {
		t.Fatal("shutdown did not retry the failed revocation")
	}
}

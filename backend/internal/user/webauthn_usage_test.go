package user

import (
	"os"
	"testing"

	"webkvm/internal/models"
)

func TestRecordWebAuthnUsage(t *testing.T) {
	s, dir, _ := seedStore(t)
	const id = "YQ"
	if err := s.AddWebAuthnCredential("admin", models.WebAuthnCredential{ID: id}); err != nil {
		t.Fatal(err)
	}
	check := func(store *Store, count uint32, want bool) {
		t.Helper()
		if ok, err := store.RecordWebAuthnUsage("admin", id, count); ok != want || err != nil {
			t.Fatalf("counter %d: accepted=%v, want %v; err=%v", count, ok, want, err)
		}
	}
	check(s, 0, true)
	check(s, 0, true)

	snapshot, _, err := s.FindUserByWebAuthnCredentialID(id)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		accepted bool
		err      error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			ok, err := s.RecordWebAuthnUsage("admin", id, 9)
			results <- result{ok, err}
		}()
	}
	var accepted int
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.accepted {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted concurrent assertions = %d, want 1", accepted)
	}
	if got := snapshot.WebAuthnCredentials[0].SignCount; got != 0 {
		t.Fatalf("verification snapshot changed to %d", got)
	}

	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	check(reloaded, 8, false)
	check(reloaded, 9, false)

	// Block the store's temporary file to simulate a failed durable update.
	tmp := reloaded.filePath + ".tmp"
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	if ok, err := reloaded.RecordWebAuthnUsage("admin", id, 10); ok || err == nil {
		t.Fatalf("failed save: accepted=%v, err=%v", ok, err)
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	check(reloaded, 10, true)
}

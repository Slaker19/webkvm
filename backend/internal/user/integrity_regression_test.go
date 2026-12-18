package user

import (
	"os"
	"path/filepath"
	"testing"
	"webkvm/internal/models"
)

func regressionAccount(t *testing.T, s *Store) models.User {
	t.Helper()
	u, err := s.Get("admin")
	if err != nil {
		t.Fatal(err)
	}
	// Reuse a synthetic store's randomly generated fixture hash, never real data.
	u.Username = "trial"
	u.Role = models.RoleViewer
	u.Revision = 1
	u.RevisionNode = "lab-a"
	if ok, err := s.Import(*u); err != nil || !ok {
		t.Fatalf("fixture import=%t err=%v", ok, err)
	}
	return *u
}
func TestRegressionStaleOwnerImport(t *testing.T) {
	s := newSyncStore(t, "lab-b")
	before := regressionAccount(t, s)
	if err := s.Delete("trial", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Merge([]models.User{before}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("trial"); err == nil {
		t.Fatal("unexpected state before owner import")
	}
	created, err := s.Import(before)
	if created || err == nil && s.users["trial"] != nil {
		t.Fatalf("stale owner imported after deletion: old revision=%d, imported revision=%d", before.Revision, s.users["trial"].Revision)
	}
}
func TestRegressionAccountAtomicSave(t *testing.T) {
	d := t.TempDir()
	s, err := NewStore(d)
	if err != nil {
		t.Fatal(err)
	}
	regressionAccount(t, s)
	// Fail only the second temporary file in our private directory.
	if err = os.Mkdir(filepath.Join(d, "users-tombstones.json.tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = s.Delete("trial", "admin"); err == nil {
		t.Fatal("failure injection was ineffective")
	}
	if _, err = s.Get("trial"); err != nil {
		t.Fatal("rollback did not restore memory")
	}
	after, err := NewStore(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = after.Get("trial"); err != nil {
		t.Fatal("failed delete rolled back in memory but account disappeared on reopen")
	}
}
func TestRegressionEpochConvergence(t *testing.T) {
	a := newSyncStore(t, "lab-a")
	b := newSyncStore(t, "lab-b")
	u := regressionAccount(t, a)
	u.SessionEpoch = 3
	u.Revision = 2
	if _, err := a.Merge([]models.User{u}); err != nil {
		t.Fatal(err)
	}
	u.Email = "fixture@example.invalid"
	u.Revision = 3
	u.RevisionNode = "lab-b"
	u.SessionEpoch = 1
	if _, err := b.Merge([]models.User{u}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Merge(b.SyncRecords()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := b.Merge(a.SyncRecords()); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Merge(b.SyncRecords()); err != nil {
			t.Fatal(err)
		}
	}
	x, _ := a.Get("trial")
	y, _ := b.Get("trial")
	if x.SessionEpoch != y.SessionEpoch || x.SessionEpoch != 3 {
		t.Fatalf("equal revision %d/%s but epochs still differ after 3 round trips: %d / %d", x.Revision, x.RevisionNode, x.SessionEpoch, y.SessionEpoch)
	}
}

func TestRegressionConcurrentDeleteEdit(t *testing.T) {
	a, b := newSyncStore(t, "lab-a"), newSyncStore(t, "lab-b")
	u := regressionAccount(t, a)
	if _, err := b.Merge([]models.User{u}); err != nil {
		t.Fatal(err)
	}
	// Both changes start from the same revision, without either seeing the other.
	if err := a.Delete("trial", "admin"); err != nil {
		t.Fatal(err)
	}
	email := "edit@example.invalid"
	edited, err := b.Update("trial", models.UpdateUserRequest{Email: &email})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.Merge([]models.User{*edited})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := a.Get("trial"); err == nil && got.Active && len(result.Conflicts) == 0 {
		t.Fatalf("concurrent delete and email edit: account active again at revision %d/%s without conflict", got.Revision, got.RevisionNode)
	}
}

func TestRegressionRejectedEdit(t *testing.T) {
	s := newSyncStore(t, "lab-a")
	before, err := s.Get("admin")
	if err != nil {
		t.Fatal(err)
	}
	inactive := false
	email := "failed@example.invalid"
	if _, err = s.Update("admin", models.UpdateUserRequest{Email: &email, Active: &inactive}); err == nil {
		t.Fatal("expected invalid update to be rejected")
	}
	now, err := s.Get("admin")
	if err != nil {
		t.Fatal(err)
	}
	if before.Email != now.Email {
		t.Fatalf("invalid update returned error but the email changed in memory, revision changed=%t", before.Revision != now.Revision)
	}
}

func TestRegressionFailedEditPropagation(t *testing.T) {
	d := t.TempDir()
	s, err := NewStore(d)
	if err != nil {
		t.Fatal(err)
	}
	s.SetNodeID("lab-a")
	original := regressionAccount(t, s)
	other := newSyncStore(t, "lab-b")
	if _, err = other.Merge([]models.User{original}); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(d, "users.json.tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	email := "not-saved@example.invalid"
	if _, err = s.Update("trial", models.UpdateUserRequest{Email: &email}); err == nil {
		t.Fatal("expected simulated write failure")
	}
	if _, err = other.Merge(s.SyncRecords()); err != nil {
		t.Fatal(err)
	}
	got, err := other.Get("trial")
	if err != nil {
		t.Fatal(err)
	}
	if got.Email == email {
		t.Fatalf("unsaved edit propagated from memory to peer after write failure at revision %d", got.Revision)
	}
}

func TestRegressionControlDelete(t *testing.T) {
	a := newSyncStore(t, "lab-a")
	source := regressionAccount(t, a)
	if err := a.Delete("trial", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Merge([]models.User{source}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Get("trial"); err == nil {
		t.Fatal("normal merge restored a stale record")
	}
}

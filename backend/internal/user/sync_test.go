package user

import (
	"os"
	"path/filepath"
	"testing"

	"webkvm/internal/models"
)

func newSyncStore(t *testing.T, node string) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetNodeID(node)
	return s
}

func TestSyncMergePropagatesCreateUpdateDeleteAndRevive(t *testing.T) {
	a := newSyncStore(t, "node-a")
	b := newSyncStore(t, "node-b")

	if _, err := a.Create(models.CreateUserRequest{
		Username: "bob", Password: "Str0ng-Pass#2026", Role: models.RoleOperator,
	}); err != nil {
		t.Fatal(err)
	}
	bob, _ := a.Get("bob")
	if bob.Revision == 0 || bob.RevisionNode != "node-a" {
		t.Fatalf("create not stamped: %+v", bob)
	}
	if sum, err := b.Merge(a.SyncRecords()); err != nil || sum.Applied == 0 {
		t.Fatalf("merge create into b: %+v err=%v", sum, err)
	}
	if _, ok := b.Validate("bob", "Str0ng-Pass#2026"); !ok {
		t.Fatal("bob cannot log in on the peer")
	}

	// Update on B propagates back to A with a higher revision.
	newRole := models.RoleViewer
	if _, err := b.Update("bob", models.UpdateUserRequest{Role: &newRole}); err != nil {
		t.Fatal(err)
	}
	if sum, err := a.Merge(b.SyncRecords()); err != nil || sum.Applied == 0 {
		t.Fatalf("merge update into a: %+v err=%v", sum, err)
	}
	if u, _ := a.Get("bob"); u == nil || u.Role != models.RoleViewer {
		t.Fatalf("role did not replicate: %+v", u)
	}

	// Delete on A creates a tombstone that wins over an older active copy.
	beforeDelete := b.SyncRecords()
	if err := a.Delete("bob", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Get("bob"); err == nil {
		t.Fatal("deleted user still present on A")
	}
	if sum, err := b.Merge(a.SyncRecords()); err != nil || sum.Deleted == 0 {
		t.Fatalf("merge delete into b: %+v err=%v", sum, err)
	}
	if _, err := b.Get("bob"); err == nil {
		t.Fatal("tombstone did not delete bob on B")
	}
	// A stale pre-delete snapshot must not resurrect the account.
	if _, err := b.Merge(beforeDelete); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get("bob"); err == nil {
		t.Fatal("stale snapshot resurrected a deleted user")
	}

	// Recreating the username uses a newer revision and wins over the tombstone.
	if _, err := b.Create(models.CreateUserRequest{
		Username: "bob", Password: "Another-Str0ng#2026", Role: models.RoleOperator,
	}); err != nil {
		t.Fatal(err)
	}
	if sum, err := a.Merge(b.SyncRecords()); err != nil || sum.Applied == 0 {
		t.Fatalf("merge recreate into a: %+v err=%v", sum, err)
	}
	if _, ok := a.Validate("bob", "Another-Str0ng#2026"); !ok {
		t.Fatal("recreated account did not converge")
	}
}

func TestSyncMergeOfflineDeleteDoesNotResurrectOnReconnect(t *testing.T) {
	main := newSyncStore(t, "main")
	secondary := newSyncStore(t, "secondary")
	if _, err := main.Create(models.CreateUserRequest{
		Username: "carol", Password: "Str0ng-Pass#2026", Role: models.RoleOperator,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := secondary.Merge(main.SyncRecords()); err != nil {
		t.Fatal(err)
	}
	// Main goes away; secondary deletes carol and creates dave locally.
	if err := secondary.Delete("carol", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := secondary.Create(models.CreateUserRequest{
		Username: "dave", Password: "Str0ng-Pass#2026", Role: models.RoleOperator,
	}); err != nil {
		t.Fatal(err)
	}
	// Main returns with its stale state; both directions merge.
	if _, err := main.Merge(secondary.SyncRecords()); err != nil {
		t.Fatal(err)
	}
	if _, err := secondary.Merge(main.SyncRecords()); err != nil {
		t.Fatal(err)
	}
	if _, err := main.Get("carol"); err == nil {
		t.Fatal("deleted account was resurrected on the returning node")
	}
	if _, err := main.Get("dave"); err != nil {
		t.Fatal("offline-created account was lost on the returning node")
	}
	if _, err := secondary.Get("dave"); err != nil {
		t.Fatal("offline-created account missing on the secondary")
	}
}

func TestSyncLegacyConflictsAreKeptUntilEdited(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	mkFile := func(dir, hash string) {
		raw := `[{"username":"legacy","password_hash":"` + hash + `","role":"operator","active":true},` +
			`{"username":"admin","password_hash":"` + hash + `","role":"admin","active":true}]`
		if err := os.WriteFile(filepath.Join(dir, "users.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mkFile(dirA, mustHash(t, "Password-Legacy-A1!"))
	mkFile(dirB, mustHash(t, "Password-Legacy-B2!"))
	a, err := NewStore(dirA)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewStore(dirB)
	if err != nil {
		t.Fatal(err)
	}
	a.SetNodeID("node-a")
	b.SetNodeID("node-b")
	sum, err := a.Merge(b.SyncRecords())
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Conflicts) == 0 {
		t.Fatal("expected a legacy conflict for diverging records")
	}
	if _, ok := a.Validate("legacy", "Password-Legacy-A1!"); !ok {
		t.Fatal("merge overwrote the local legacy password")
	}
	// Once one node actually edits the legacy user, its new revision wins.
	role := models.RoleViewer
	if _, err := a.Update("legacy", models.UpdateUserRequest{Role: &role}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Merge(a.SyncRecords()); err != nil {
		t.Fatal(err)
	}
	if u, _ := b.Get("legacy"); u == nil || u.Role != models.RoleViewer {
		t.Fatalf("edited legacy user did not converge: %+v", u)
	}
}

func TestTombstoneSurvivesRestartAndRevisionsBumpOnlyOnRealChange(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.SetNodeID("node-a")
	if _, err := s.Create(models.CreateUserRequest{
		Username: "erin", Password: "Str0ng-Pass#2026", Role: models.RoleOperator,
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Get("erin")
	// Saving the same values (even reordered allowlists) must not bump revision.
	pools := []string{"p2", "p1"}
	if _, err := s.Update("erin", models.UpdateUserRequest{AllowedPools: &pools}); err != nil {
		t.Fatal(err)
	}
	mid, _ := s.Get("erin")
	poolsReordered := []string{"p1", "p2"}
	if _, err := s.Update("erin", models.UpdateUserRequest{AllowedPools: &poolsReordered}); err != nil {
		t.Fatal(err)
	}
	after, _ := s.Get("erin")
	if mid.Revision <= before.Revision || after.Revision != mid.Revision {
		t.Fatalf("revision bumps: before=%d mid=%d after=%d", before.Revision, mid.Revision, after.Revision)
	}
	if err := s.Delete("erin", "admin"); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.Get("erin"); err == nil {
		t.Fatal("deleted user came back after restart")
	}
	found := false
	for _, rec := range reloaded.SyncRecords() {
		if rec.Username == "erin" && rec.Deleted {
			found = true
		}
	}
	if !found {
		t.Fatal("tombstone did not survive restart")
	}
}

func TestPromoteMakesLocalConflictSideWin(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	mkFile := func(dir, hash string) {
		raw := `[{"username":"legacy","password_hash":"` + hash + `","role":"operator","active":true},` +
			`{"username":"admin","password_hash":"` + hash + `","role":"admin","active":true}]`
		if err := os.WriteFile(filepath.Join(dir, "users.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mkFile(dirA, mustHash(t, "Password-Legacy-A1!"))
	mkFile(dirB, mustHash(t, "Password-Legacy-B2!"))
	a, _ := NewStore(dirA)
	b, _ := NewStore(dirB)
	a.SetNodeID("node-a")
	b.SetNodeID("node-b")
	if _, err := a.Merge(b.SyncRecords()); err != nil {
		t.Fatal(err)
	}
	if n, err := a.Promote([]string{"legacy"}); err != nil || n != 1 {
		t.Fatalf("promote: n=%d err=%v", n, err)
	}
	if _, err := b.Merge(a.SyncRecords()); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Validate("legacy", "Password-Legacy-A1!"); !ok {
		t.Fatal("promoted local side did not win")
	}
}

func TestSyncNeverLeavesNoActiveAdmin(t *testing.T) {
	a := newSyncStore(t, "node-a")
	rec := models.User{
		Username: "admin", PasswordHash: mustHash(t, "Str0ng-Pass#2026"),
		Role: models.RoleAdmin, Active: true,
	}
	if _, err := a.Merge([]models.User{rec}); err != nil {
		t.Fatal(err)
	}
	// Even with a newer revision, a peer must not deactivate the only admin.
	rec.Revision = 99
	rec.RevisionNode = "node-b"
	rec.Active = false
	if _, err := a.Merge([]models.User{rec}); err == nil {
		t.Fatal("merge accepted a state with no active admin")
	}
	if _, err := a.Get("admin"); err != nil {
		t.Fatal("rollback lost the admin account")
	}
}

package teams

import (
	"os"
	"path/filepath"
	"testing"
)

func newSyncTeamStore(t *testing.T, node string) *Store {
	t.Helper()
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetNodeID(node)
	return s
}

func TestTeamSyncCreateUpdateDeleteAndRevive(t *testing.T) {
	a := newSyncTeamStore(t, "node-a")
	b := newSyncTeamStore(t, "node-b")
	if err := a.Set(Team{Name: "dev", Members: []string{"alvin"}, Description: "developers"}); err != nil {
		t.Fatal(err)
	}
	if sum, err := b.Merge(a.SyncRecords()); err != nil || sum.Applied == 0 {
		t.Fatalf("merge create: %+v err=%v", sum, err)
	}
	if got, ok := b.Get("dev"); !ok || len(got.Members) != 1 || got.Members[0] != "alvin" {
		t.Fatalf("team not created on peer: %+v", got)
	}
	if err := b.Set(Team{Name: "dev", Members: []string{"alvin", "bob"}, Description: "developers"}); err != nil {
		t.Fatal(err)
	}
	if sum, err := a.Merge(b.SyncRecords()); err != nil || sum.Applied == 0 {
		t.Fatalf("merge update: %+v err=%v", sum, err)
	}
	if got, _ := a.Get("dev"); len(got.Members) != 2 {
		t.Fatalf("update did not replicate: %+v", got)
	}
	beforeDelete := b.SyncRecords()
	if err := a.Delete("dev"); err != nil {
		t.Fatal(err)
	}
	if sum, err := b.Merge(a.SyncRecords()); err != nil || sum.Deleted == 0 {
		t.Fatalf("merge delete: %+v err=%v", sum, err)
	}
	if _, ok := b.Get("dev"); ok || !b.IsRetired("dev") {
		t.Fatal("tombstone did not delete and retire dev on peer")
	}
	if _, err := b.Merge(beforeDelete); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Get("dev"); ok {
		t.Fatal("stale snapshot resurrected a deleted team")
	}
	if err := b.Set(Team{Name: "dev", Members: []string{"alvin"}}); err != nil {
		t.Fatal(err)
	}
	if sum, err := a.Merge(b.SyncRecords()); err != nil || sum.Applied == 0 {
		t.Fatalf("merge revive: %+v err=%v", sum, err)
	}
	if got, ok := a.Get("dev"); !ok || len(got.Members) != 1 {
		t.Fatalf("recreated team did not converge: %+v ok=%v", got, ok)
	}
}

func TestTeamTombstoneSurvivesRestartOutsideTeamsJSON(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.SetNodeID("node-a")
	if err := s.Set(Team{Name: "ops", Members: []string{"alvin"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("ops"); err != nil {
		t.Fatal(err)
	}
	teamsRaw, err := os.ReadFile(filepath.Join(dir, "teams.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(teamsRaw) == "" || containString(string(teamsRaw), `"deleted": true`) {
		t.Fatalf("teams.json must keep only active teams: %s", teamsRaw)
	}
	if _, err := os.Stat(filepath.Join(dir, "teams-tombstones.json")); err != nil {
		t.Fatalf("separate tombstone file missing: %v", err)
	}
	reloaded, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Get("ops"); ok || !reloaded.IsRetired("ops") {
		t.Fatal("deleted team state did not survive restart")
	}
}

func containString(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestTeamTombstoneFileWithoutTeamsJSONStillRetires(t *testing.T) {
	dir := t.TempDir()
	raw := `[{"name":"gone","deleted":true,"revision":4,"revision_node":"node-a"}]`
	if err := os.WriteFile(filepath.Join(dir, "teams-tombstones.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !s.IsRetired("gone") {
		t.Fatal("tombstone-only store lost retired state")
	}
	if recs := s.SyncRecords(); len(recs) != 1 || !recs[0].Deleted || recs[0].Revision != 4 {
		t.Fatalf("tombstone not exported: %+v", recs)
	}
}

func TestTeamLegacyConflictsAreKeptUntilEdited(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	write := func(dir, desc string) {
		raw := `{"version":1,"teams":{"dev":{"name":"dev","members":["alvin"],"description":"` + desc + `"}}}`
		if err := os.WriteFile(filepath.Join(dir, "teams.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(dirA, "A")
	write(dirB, "B")
	a, err := New(dirA)
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(dirB)
	if err != nil {
		t.Fatal(err)
	}
	a.SetNodeID("node-a")
	b.SetNodeID("node-b")
	if sum, err := a.Merge(b.SyncRecords()); err != nil || len(sum.Conflicts) == 0 {
		t.Fatalf("expected legacy conflict: %+v err=%v", sum, err)
	}
	if got, _ := a.Get("dev"); got.Description != "A" {
		t.Fatalf("merge overwrote local legacy team: %+v", got)
	}
	if err := a.Set(Team{Name: "dev", Members: []string{"alvin"}, Description: "A2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Merge(a.SyncRecords()); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Get("dev"); got.Description != "A2" {
		t.Fatalf("edited team did not converge: %+v", got)
	}
}

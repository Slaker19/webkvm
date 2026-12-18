package teams

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRegressionTeamAtomicSave(t *testing.T) {
	d := t.TempDir()
	s, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Set(Team{Name: "lab", Members: []string{"trial"}}); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(d, "teams-tombstones.json.tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = s.Delete("lab"); err == nil {
		t.Fatal("failure injection was ineffective")
	}
	if _, ok := s.Get("lab"); !ok {
		t.Fatal("rollback did not restore memory")
	}
	after, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := after.Get("lab"); !ok {
		t.Fatal("failed delete rolled back in memory but team disappeared on reopen")
	}
}

func TestRegressionConcurrentTeamDeleteEdit(t *testing.T) {
	a, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a.SetNodeID("lab-a")
	b.SetNodeID("lab-b")
	team := Team{Name: "lab", Members: []string{"trial"}}
	if err = a.Set(team); err != nil {
		t.Fatal(err)
	}
	if _, err = b.Merge(a.SyncRecords()); err != nil {
		t.Fatal(err)
	}
	if err = a.Delete("lab"); err != nil {
		t.Fatal(err)
	}
	team.Description = "offline edit"
	if err = b.Set(team); err != nil {
		t.Fatal(err)
	}
	result, err := a.Merge(b.SyncRecords())
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := a.Get("lab"); ok && len(result.Conflicts) == 0 {
		t.Fatalf("concurrent delete and description edit: team returned at revision %d/%s without conflict", got.Revision, got.RevisionNode)
	}
}

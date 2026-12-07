package teams

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"z", "a"} {
		if err := s.Set(Team{Name: name, Members: []string{"alice"}, Description: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	s, err = New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.MembersOf("alice"); !reflect.DeepEqual(got, []string{"a", "z"}) {
		t.Fatal(got)
	}
	if got := s.List(); len(got) != 2 || got[0].Name != "a" {
		t.Fatal(got)
	}
	got, ok := s.Get("a")
	if !ok || got.Description != "test" {
		t.Fatal(got)
	}
	got.Members[0] = "changed"
	if got, _ := s.Get("a"); got.Members[0] != "alice" {
		t.Fatal(got)
	}
	if err := s.Delete("a"); err != nil {
		t.Fatal(err)
	}
}

// A legacy teams.json without the retired field must keep loading, so an
// upgrade does not fail and a rollback to an older binary is safe.
func TestLegacyFileWithoutRetiredField(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"version":1,"teams":{"dev":{"name":"dev","members":["alice"]}}}`
	if err := os.WriteFile(filepath.Join(dir, "teams.json"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("dev"); !ok {
		t.Fatal("legacy team not loaded")
	}
	if s.IsRetired("dev") {
		t.Fatal("legacy team read as retired")
	}
}

// Deleting a team retires its name so the legacy group list cannot grant
// access again, and recreating the team clears the retirement.
func TestRetiredNameSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set(Team{Name: "dev", Members: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("dev"); err != nil {
		t.Fatal(err)
	}
	s, err = New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !s.IsRetired("dev") {
		t.Fatal("retired name did not survive the restart")
	}
	if _, ok := s.Get("dev"); ok {
		t.Fatal("deleted team came back")
	}
	if err := s.Set(Team{Name: "dev", Members: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	if s.IsRetired("dev") {
		t.Fatal("recreating the team did not clear the retirement")
	}
}

func TestCorruptAndInvalidNames(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "teams.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := New(dir)
	if err == nil || len(s.List()) != 0 {
		t.Fatal(s, err)
	}
	s, err = New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", " ", " x", "x ", "a/b", `a\b`, "a..b"} {
		if err := s.Set(Team{Name: name}); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
}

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

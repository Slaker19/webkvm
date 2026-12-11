package volumes

import (
	"os"
	"path/filepath"
	"testing"

	"webkvm/internal/models"
)

func TestStorePersistenceAndValidation(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set("pool", "disk", Owner{Owner: "alice", Groups: []string{"dev"}}); err != nil {
		t.Fatal(err)
	}
	s2, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if o, ok := s2.Get("pool", "disk"); !ok || o.Owner != "alice" || len(o.Groups) != 1 {
		t.Fatalf("reload: %#v %v", o, ok)
	}
	if _, err := os.Stat(filepath.Join(dir, "volumes.json.tmp")); !os.IsNotExist(err) {
		t.Fatalf("tmp remains: %v", err)
	}
	for _, bad := range []string{"", "..", "a/b", `a\b`} {
		if s.Set(bad, "x", Owner{}) == nil || s.Set("x", bad, Owner{}) == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if err := s2.Delete("pool", "disk"); err != nil || len(s2.List()) != 0 {
		t.Fatalf("delete: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "volumes.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	s3, err := New(dir)
	if err == nil || s3 == nil || len(s3.List()) != 0 {
		t.Fatalf("corrupt: %#v %v", s3, err)
	}
}

func TestRelocatePreservesRegistrationsOnSaveFailure(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set("original", "disk", Owner{Owner: "owner"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("target", "disk", Owner{Owner: "stale"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "volumes.json.tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.Relocate([]models.VolumeRelocation{
		{SourcePool: "original", SourceName: "disk", DestPool: "target", DestName: "disk"},
	}); err == nil {
		t.Fatal("expected persistence failure")
	}
	if o, _ := s.Get("original", "disk"); o.Owner != "owner" {
		t.Fatalf("source changed on failure: %+v", o)
	}
	if o, _ := s.Get("target", "disk"); o.Owner != "stale" {
		t.Fatalf("destination changed on failure: %+v", o)
	}
}

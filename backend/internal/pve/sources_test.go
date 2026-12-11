package pve

import (
	"os"
	"path/filepath"
	"testing"
)

func newSources(t *testing.T) *Sources {
	t.Helper()
	return &Sources{Path: filepath.Join(t.TempDir(), "pve-sources.json")}
}

func TestSourcesRoundTrip(t *testing.T) {
	s := newSources(t)
	if list, err := s.LoadAll(); err != nil || len(list) != 0 {
		t.Fatalf("empty: %v %v", list, err)
	}
	a := Connection{Host: "pve", Port: 8006, SSHPort: 22, TokenID: "u@pve!t", TokenSecret: "a", TLSCert: "aa"}
	b := Connection{Host: "pve2", Port: 8006, SSHPort: 22, TokenID: "u@pve!t", TokenSecret: "b"}
	if err := s.Put(a); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(b); err != nil {
		t.Fatal(err)
	}
	list, err := s.LoadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("want 2 sources, got %d", len(list))
	}
	fi, err := os.Stat(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("sources file is readable by others: %v", fi.Mode().Perm())
	}

	// Re-adding the same host replaces it, never duplicates it.
	a.TokenSecret = "a2"
	if err := s.Put(a); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Get("PVE") // host match is case-insensitive
	if err != nil || !ok {
		t.Fatalf("Get: %v %v", ok, err)
	}
	if got.TokenSecret != "a2" {
		t.Errorf("replacement did not land: %q", got.TokenSecret)
	}

	if err := s.Delete("pve"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Get("pve"); ok {
		t.Error("source survived Delete")
	}
	if _, ok, _ := s.Get("pve2"); !ok {
		t.Error("Delete removed the wrong source")
	}
}

func TestSourcesMigratesTheSingleConnectionFile(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "pve-connection.json")
	if err := os.WriteFile(legacy, []byte(`{"host":"old","port":8006,"token_id":"u@pve!t","token_secret":"s"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Sources{Path: filepath.Join(dir, "pve-sources.json")}
	list, err := s.LoadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Host != "old" {
		t.Fatalf("legacy connection not migrated: %+v", list)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Error("legacy file was not removed")
	}
	// Running again must not lose it.
	if list, err := s.LoadAll(); err != nil || len(list) != 1 {
		t.Fatalf("second load: %v %v", list, err)
	}
}

func TestSourcesRejectsCorruptFile(t *testing.T) {
	s := newSources(t)
	if err := os.WriteFile(s.Path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadAll(); err == nil {
		t.Error("corrupt sources file read as empty instead of failing")
	}
}

func TestPublicConnectionHidesSecrets(t *testing.T) {
	c := Connection{Host: "pve", TokenSecret: "secret", Password: "rootpw"}
	pub := PublicConnection(c)
	if pub.TokenSecret != "" || pub.Password != "" {
		t.Errorf("secret leaked: %+v", pub)
	}
	if pub.Host != "pve" {
		t.Errorf("host lost: %+v", pub)
	}
}

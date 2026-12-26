package tokens

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m, goleak.IgnoreCurrent())
}

func TestStoreCreateAndValidate(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	tok, plain, err := s.Create("ci-deploy", "alice", "operator", []string{"vms.read"}, 24*time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	if plain == "" {
		t.Fatal("plain token empty")
	}
	if tok.Name != "ci-deploy" {
		t.Fatalf("name = %q", tok.Name)
	}
	if !strings.HasPrefix(plain, "wvmb_") {
		t.Fatalf("plain missing prefix: %q", plain)
	}
	// Validate the plain.
	got, err := s.Validate(plain)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if got.Username != "alice" {
		t.Fatalf("username = %q", got.Username)
	}
}

func TestStoreValidateWrongToken(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	_, err := s.Validate("wvmb_bogus")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestStoreRevoke(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	_, plain, _ := s.Create("t1", "bob", "viewer", nil, time.Hour, 0)
	id := lookupID(t, s, plain)
	if err := s.Revoke(id, "bob", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Validate(plain); err == nil {
		t.Fatal("expected revoked token to fail")
	}
}

// Regression test: Revoke/Delete must authorize based on the CALLER's
// own role, never the target token's recorded role. A prior version
// checked `t.Role != "admin"` (the target token's role), which let any
// non-owner caller revoke/delete a token that happened to belong to an
// admin, as long as they weren't claiming to be that admin themselves.
func TestStoreRevoke_NonOwnerNonAdminCannotRevokeAdminToken(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	_, plain, _ := s.Create("admin-token", "root", "admin", nil, time.Hour, 0)
	id := lookupID(t, s, plain)
	if err := s.Revoke(id, "mallory", false); err == nil {
		t.Fatal("expected a non-owner, non-admin caller to be rejected")
	}
	if _, err := s.Validate(plain); err != nil {
		t.Fatal("token should still be valid: the unauthorized revoke must not have applied")
	}
}

func TestStoreDelete_NonOwnerNonAdminCannotDeleteAdminToken(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	_, plain, _ := s.Create("admin-token", "root", "admin", nil, time.Hour, 0)
	id := lookupID(t, s, plain)
	if err := s.Delete(id, "mallory", false); err == nil {
		t.Fatal("expected a non-owner, non-admin caller to be rejected")
	}
	if _, err := s.Validate(plain); err != nil {
		t.Fatal("token should still exist: the unauthorized delete must not have applied")
	}
}

func TestStoreRevoke_CallerAdminCanRevokeAnyToken(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	_, plain, _ := s.Create("t1", "bob", "viewer", nil, time.Hour, 0)
	id := lookupID(t, s, plain)
	if err := s.Revoke(id, "someone-else", true); err != nil {
		t.Fatalf("admin caller should be able to revoke any token: %v", err)
	}
	if _, err := s.Validate(plain); err == nil {
		t.Fatal("expected revoked token to fail")
	}
}

func TestStoreListByUser(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	_, _, _ = s.Create("a", "alice", "operator", nil, time.Hour, 0)
	_, _, _ = s.Create("b", "bob", "viewer", nil, time.Hour, 0)
	_, _, _ = s.Create("c", "alice", "operator", nil, time.Hour, 0)
	got := s.List("alice")
	if len(got) != 2 {
		t.Fatalf("alice list len = %d, want 2", len(got))
	}
}

func TestStorePurgeExpired(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	_, _, _ = s.Create("old", "alice", "viewer", nil, time.Nanosecond, 0)
	time.Sleep(10 * time.Millisecond)
	n, err := s.PurgeExpired()
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("purged = %d, want 1", n)
	}
}

func TestStoreFileExists(t *testing.T) {
	dir := t.TempDir()
	_, _ = New(dir)
	if _, err := os.Stat(filepath.Join(dir, "api-tokens.json")); err != nil {
		t.Fatal(err)
	}
}

func lookupID(t *testing.T, s *Store, plain string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(plain))
	hash := hex.EncodeToString(sum[:])
	id := hash[:16]
	for _, tok := range s.toks {
		if tok.ID == id {
			return tok.ID
		}
	}
	t.Fatal("token not found")
	return ""
}

// A version from before scopes reads only "hash": it must not find one for a
// limited token, or it would accept it without its limit.
func TestLimitedTokenIsUnusableByOlderVersions(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, limited, err := s.Create("limited", "admin", "admin", []string{"read"}, time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, full, err := s.Create("full", "admin", "admin", nil, time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "api-tokens.json")
	var old []map[string]any
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &old); err != nil {
		t.Fatal(err)
	}
	for _, e := range old {
		if hasHash := e["hash"] != ""; hasHash != (e["name"] == "full") {
			t.Errorf("%v: hash = %v", e["name"], e["hash"])
		}
	}

	again, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := again.Validate(limited)
	if err != nil || len(tok.Scopes) != 1 {
		t.Fatalf("limited token after a restart: %+v, %v", tok, err)
	}
	if _, err := again.Validate(full); err != nil {
		t.Fatal(err)
	}

	// The older version rewrites the file without the fields it does not know.
	for _, e := range old {
		delete(e, "scopes")
		delete(e, "scoped_hash")
	}
	data, _ = json.Marshal(old)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	back, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := back.Validate(limited); err == nil {
		t.Error("the limited token came back without its limit")
	}
	if _, err := back.Validate(full); err != nil {
		t.Error(err)
	}
}

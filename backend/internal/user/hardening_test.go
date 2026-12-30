package user

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"webkvm/internal/auth"
)

// New passwords must carry the target cost; a weaker hash is what an offline
// attacker gets out of a stolen users.json.
func TestNewPasswordsUseTheTargetCost(t *testing.T) {
	t.Setenv("WEBKVM_TEST_BCRYPT_COST", "12")
	s, _, _ := seedStore(t)
	mkUser(t, s, "dave")
	u, err := s.Get("dave")
	if err != nil {
		t.Fatal(err)
	}
	cost, err := bcrypt.Cost([]byte(u.PasswordHash))
	if err != nil {
		t.Fatal(err)
	}
	if cost != passwordBcryptCost {
		t.Fatalf("hash cost = %d, want %d", cost, passwordBcryptCost)
	}
}

// A successful login upgrades a legacy cost-10 hash without touching the
// password, and a stale upgrade cannot overwrite a newer password.
func TestUpgradePasswordHash(t *testing.T) {
	t.Setenv("WEBKVM_TEST_BCRYPT_COST", "12")
	s, _, _ := seedStore(t)
	mkUser(t, s, "erin")

	u, _ := s.Get("erin")
	legacy, err := bcrypt.GenerateFromPassword([]byte("Str0ng-Pass#2026"), 10)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	u.PasswordHash = string(legacy)
	s.users["erin"] = u
	if err := s.save(); err != nil {
		s.mu.Unlock()
		t.Fatal(err)
	}
	s.mu.Unlock()

	if err := s.UpgradePasswordHash("erin", "Str0ng-Pass#2026"); err != nil {
		t.Fatal(err)
	}
	u, _ = s.Get("erin")
	cost, _ := bcrypt.Cost([]byte(u.PasswordHash))
	if cost != passwordBcryptCost {
		t.Fatalf("after upgrade cost = %d, want %d", cost, passwordBcryptCost)
	}
	if _, ok := s.Validate("erin", "Str0ng-Pass#2026"); !ok {
		t.Fatal("password stopped working after the upgrade")
	}

	// Simulate the race the critic flagged: the password changes between the
	// login check and the rehash. The stale rehash must be a no-op.
	s.mu.Lock()
	u = s.users["erin"]
	legacy2, _ := bcrypt.GenerateFromPassword([]byte("Str0ng-Pass#2026"), 10)
	u.PasswordHash = string(legacy2)
	s.mu.Unlock()
	if err := s.ChangePassword("erin", "Str0ng-Pass#2026", "Another-Str0ng#2026"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpgradePasswordHash("erin", "Str0ng-Pass#2026"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Validate("erin", "Another-Str0ng#2026"); !ok {
		t.Fatal("a stale rehash overwrote the new password")
	}
}

// Backup codes are one-time secrets: only their bcrypt hash is stored, a code
// works once, and plaintext codes from an older file are migrated on load.
func TestBackupCodesAreHashedAndMigrated(t *testing.T) {
	s, _, _ := seedStore(t)
	mkUser(t, s, "frank")
	if err := s.EnableTOTP("frank", "JBSWY3DPEHPK3PXP", []string{"ABCD-EFGH", "IJKL-MNOP"}, auth.CurrentTOTPStep(time.Now())); err != nil {
		t.Fatal(err)
	}
	u, _ := s.Get("frank")
	if len(u.TOTPBackupCodes) != 2 {
		t.Fatalf("codes = %d", len(u.TOTPBackupCodes))
	}
	for _, c := range u.TOTPBackupCodes {
		if !strings.HasPrefix(c, "$2") {
			t.Fatalf("backup code stored in clear: %q", c)
		}
	}
	if ok, _ := s.ConsumeBackupCode("frank", "abcd-efgh"); !ok {
		t.Fatal("a valid code was rejected")
	}
	if ok, _ := s.ConsumeBackupCode("frank", "abcd-efgh"); ok {
		t.Fatal("a backup code was accepted twice")
	}

	// Migration: a file with a verbatim code is hashed on load.
	dir := t.TempDir()
	path := filepath.Join(dir, "users.json")
	plain := `[{"username":"gina","password_hash":"` + mustHash(t, "Str0ng-Pass#2026") + `","role":"operator","active":true,"totp_enabled":true,"totp_secret":"JBSWY3DPEHPK3PXP","totp_backup_codes":["OLD1-CODE"]}]`
	if err := os.WriteFile(path, []byte(plain), 0o600); err != nil {
		t.Fatal(err)
	}
	s2, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	u2, _ := s2.Get("gina")
	if len(u2.TOTPBackupCodes) != 1 || !strings.HasPrefix(u2.TOTPBackupCodes[0], "$2") {
		t.Fatalf("plaintext code not migrated: %#v", u2.TOTPBackupCodes)
	}
	if ok, _ := s2.ConsumeBackupCode("gina", "old1-code"); !ok {
		t.Fatal("the migrated code no longer works")
	}
}

// API responses must never carry the password hash or the TOTP material.
func TestUserResponseHidesSecrets(t *testing.T) {
	s, _, _ := seedStore(t)
	mkUser(t, s, "henry")
	_ = s.EnableTOTP("henry", "JBSWY3DPEHPK3PXP", []string{"ABCD-EFGH"}, auth.CurrentTOTPStep(time.Now()))
	for _, resp := range s.List() {
		raw, _ := json.Marshal(resp)
		for _, leak := range []string{"password_hash", "totp_secret", "totp_backup_codes", "session_epoch"} {
			if strings.Contains(string(raw), leak) {
				t.Fatalf("UserResponse leaks %q: %s", leak, raw)
			}
		}
	}
}

func mustHash(t *testing.T, pw string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

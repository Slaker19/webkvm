package user

import (
	"testing"
	"time"

	"webkvm/internal/auth"
)

// A TOTP code may be used once: replaying it (or an older one) is refused.
func TestConsumeLoginFactor_RejectsTOTPReplay(t *testing.T) {
	s, _, _ := seedStore(t)
	mkUser(t, s, "carol")
	secret, err := auth.GenerateTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableTOTP("carol", secret, nil); err != nil {
		t.Fatal(err)
	}
	epoch, err := s.BumpSessionEpoch("carol", "admin")
	if err != nil {
		t.Fatal(err)
	}
	// EnableTOTP burns the current step; the next step's code is fresh.
	next, _ := auth.TOTPCodeAt(secret, time.Now().Add(30*time.Second))
	if u, err := s.ConsumeLoginFactor("carol", epoch-1, next); u != nil || err != ErrMFASessionStale {
		t.Fatalf("stale TOTP attempt: accepted=%v err=%v", u != nil, err)
	}
	u, err := s.ConsumeLoginFactor("carol", epoch, next)
	if err != nil || u == nil {
		t.Fatalf("first use: accepted=%v err=%v", u != nil, err)
	}
	if u, _ := s.ConsumeLoginFactor("carol", epoch, next); u != nil {
		t.Fatal("replay of the same code must be rejected")
	}
	older, _ := auth.TOTPCodeAt(secret, time.Now())
	if u, _ := s.ConsumeLoginFactor("carol", epoch, older); u != nil {
		t.Fatal("an older step must be rejected after a newer one was used")
	}
	if u, _ := s.ConsumeLoginFactor("carol", epoch, "000000"); u != nil {
		t.Fatal("wrong code accepted")
	}
}

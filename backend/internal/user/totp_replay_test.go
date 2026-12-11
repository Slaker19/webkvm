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
	now := time.Now()
	if err := s.EnableTOTP("carol", secret, nil, auth.CurrentTOTPStep(now.Add(-30*time.Second))); err != nil {
		t.Fatal(err)
	}
	epoch, err := s.BumpSessionEpoch("carol", "admin")
	if err != nil {
		t.Fatal(err)
	}
	// The current code is fresh after enrollment with the previous step.
	next, _ := auth.TOTPCodeAt(secret, now)
	if u, err := s.ConsumeLoginFactor("carol", epoch-1, next); u != nil || err != ErrMFASessionStale {
		t.Fatalf("stale TOTP attempt: accepted=%v err=%v", u != nil, err)
	}
	ok, err := s.ConsumeTOTP("carol", next)
	if err != nil || !ok {
		t.Fatalf("first use: ok=%v err=%v", ok, err)
	}
	if u, _ := s.ConsumeLoginFactor("carol", epoch, next); u != nil {
		t.Fatal("replay of the same code must be rejected")
	}
	older, _ := auth.TOTPCodeAt(secret, now.Add(-30*time.Second))
	if ok, _ := s.ConsumeTOTP("carol", older); ok {
		t.Fatal("an older step must be rejected after a newer one was used")
	}
	if u, _ := s.ConsumeLoginFactor("carol", epoch, "000000"); u != nil {
		t.Fatal("wrong code accepted")
	}
}

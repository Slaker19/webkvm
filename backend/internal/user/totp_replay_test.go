package user

import (
	"testing"
	"time"

	"webkvm/internal/auth"
)

// A TOTP code may be used once: replaying it (or an older one) is refused.
func TestConsumeTOTP_RejectsReplay(t *testing.T) {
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
	// The current code is fresh after enrollment with the previous step.
	next, _ := auth.TOTPCodeAt(secret, now)
	ok, err := s.ConsumeTOTP("carol", next)
	if err != nil || !ok {
		t.Fatalf("first use: ok=%v err=%v", ok, err)
	}
	if ok, _ := s.ConsumeTOTP("carol", next); ok {
		t.Fatal("replay of the same code must be rejected")
	}
	older, _ := auth.TOTPCodeAt(secret, now.Add(-30*time.Second))
	if ok, _ := s.ConsumeTOTP("carol", older); ok {
		t.Fatal("an older step must be rejected after a newer one was used")
	}
	if ok, _ := s.ConsumeTOTP("carol", "000000"); ok {
		t.Fatal("wrong code accepted")
	}
}

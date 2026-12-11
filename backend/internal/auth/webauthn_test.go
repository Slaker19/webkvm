package auth

import (
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"webkvm/internal/config"
	"webkvm/internal/models"

	"github.com/go-webauthn/webauthn/webauthn"
)

func TestWebAuthnConfigValidation(t *testing.T) {
	cases := []struct {
		rpid   string
		origin string
	}{
		{"localhost", "https://localhost:8081"},
		{"localhost", "http://localhost:8080"},
		{"webkvm.local", "https://webkvm.local:8081"},
		{"kvm.myhome.org", "https://kvm.myhome.org"},
	}

	for _, tc := range cases {
		w, err := webauthn.New(&webauthn.Config{
			RPDisplayName: "WebKVM",
			RPID:          tc.rpid,
			RPOrigins:     []string{tc.origin},
		})
		if err != nil {
			t.Fatalf("webauthn.New failed for %s (%s): %v", tc.rpid, tc.origin, err)
		}
		if w == nil {
			t.Fatalf("expected webauthn instance, got nil")
		}
	}
}

func TestResolveRPIDAndOrigin(t *testing.T) {
	tests := []struct {
		name        string
		cfg         config.Config
		wantID      string
		wantOrigins []string
		wantErr     string
	}{
		{name: "fallback ignores HTTP Origin header", wantID: "kvm.example.com", wantOrigins: []string{"https://kvm.example.com"}},
		{name: "configured origins with automatic id", cfg: config.Config{WebAuthnRPOrigins: []string{"https://kvm.example.com:8443", "https://other.kvm.example.com"}}, wantID: "kvm.example.com", wantOrigins: []string{"https://kvm.example.com:8443", "https://other.kvm.example.com"}},
		{name: "configured id requires origin", cfg: config.Config{WebAuthnRPID: "example.com"}, wantErr: "WEBAUTHN_RP_ORIGIN"},
		{name: "configured origins", cfg: config.Config{WebAuthnRPID: "example.com", WebAuthnRPOrigins: []string{"https://kvm.example.com"}}, wantID: "example.com", wantOrigins: []string{"https://kvm.example.com"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "https://kvm.example.com/", nil)
			r.Header.Set("Origin", "https://evil.example.com")
			id, origins, err := NewWebAuthnManager(&tt.cfg).ResolveRPIDAndOrigin(r)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil || id != tt.wantID || !reflect.DeepEqual(origins, tt.wantOrigins) {
				t.Fatalf("got %q %v, error %v", id, origins, err)
			}
		})
	}
}

func TestWebAuthnCeremoniesRetainOriginPolicy(t *testing.T) {
	cfg := &config.Config{WebAuthnRPOrigins: []string{"https://kvm.example.com:8443"}}
	m := NewWebAuthnManager(cfg)
	r := httptest.NewRequest("POST", "https://kvm.example.com:8443/", nil)
	_, loginID, err := m.BeginLogin(nil, r)
	if err != nil {
		t.Fatal(err)
	}
	_, registrationID, err := m.BeginRegistration(&models.User{Username: "alice"}, r)
	if err != nil {
		t.Fatal(err)
	}

	// An already started ceremony keeps its original allowlist.
	cfg.WebAuthnRPOrigins[0] = "https://other.kvm.example.com"
	for _, id := range []string{loginID, registrationID} {
		session := m.sessions[id]
		if session == nil || session.verifier == nil {
			t.Fatal("expected ceremony to retain its verifier")
		}
		if got := session.verifier.Config.RPOrigins; !reflect.DeepEqual(got, []string{"https://kvm.example.com:8443"}) {
			t.Errorf("ceremony origins = %v, want only the origin allowed at initiation", got)
		}
	}
}

func TestWebAuthnSessionLimit(t *testing.T) {
	m := NewWebAuthnManager(&config.Config{})
	r := httptest.NewRequest("POST", "https://kvm.example.com/", nil)
	var last string
	for i := 0; i < 2000; i++ {
		_, id, err := m.BeginLogin(nil, r)
		if err != nil {
			t.Fatal(err)
		}
		last = id
	}
	if len(m.sessions) > maxWebAuthnSessions || m.sessions[last] == nil {
		t.Fatalf("sessions=%d, last present=%v", len(m.sessions), m.sessions[last] != nil)
	}
}

func TestWebAuthnSessionEviction(t *testing.T) {
	m := NewWebAuthnManager(&config.Config{})
	now := time.Now()
	m.storeSession(&WebAuthnSession{ID: "stale", CreatedAt: now.Add(-11 * time.Minute)})
	for i := 0; i < maxWebAuthnSessions; i++ {
		id := fmt.Sprintf("session-%d", i)
		m.storeSession(&WebAuthnSession{ID: id, CreatedAt: now.Add(time.Duration(i) * time.Nanosecond)})
	}
	m.storeSession(&WebAuthnSession{ID: "new", CreatedAt: now.Add(time.Second)})
	if len(m.sessions) != maxWebAuthnSessions || m.sessions["stale"] != nil || m.sessions["session-0"] != nil || m.sessions["new"] == nil {
		t.Fatal("expected expired and oldest sessions to be evicted, retaining the new session")
	}
}

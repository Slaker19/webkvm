package auth

import (
	"testing"

	"github.com/go-webauthn/webauthn/webauthn"

	"webkvm/internal/models"
)

func TestCredentialAfterLogin_CarriesLibrarySignCount(t *testing.T) {
	stored := &models.WebAuthnCredential{ID: "abc", SignCount: 5}
	lib := &webauthn.Credential{Authenticator: webauthn.Authenticator{SignCount: 9}}
	got, err := credentialAfterLogin(stored, lib)
	if err != nil {
		t.Fatal(err)
	}
	if got.SignCount != 9 {
		t.Fatalf("SignCount = %d, want 9 (from the library result)", got.SignCount)
	}
	if stored.SignCount != 5 {
		t.Fatal("stored credential must not be mutated")
	}
}

func TestCredentialAfterLogin_RejectsCloneWarning(t *testing.T) {
	stored := &models.WebAuthnCredential{ID: "abc", SignCount: 5}
	lib := &webauthn.Credential{Authenticator: webauthn.Authenticator{SignCount: 5, CloneWarning: true}}
	if _, err := credentialAfterLogin(stored, lib); err == nil {
		t.Fatal("clone warning must fail the login")
	}
}

func TestWebAuthnCredentials_UsePersistedSignCount(t *testing.T) {
	for _, tt := range []struct {
		name      string
		persisted uint32
		asserted  uint32
		wantClone bool
	}{
		{"repeated", 9, 9, true},
		{"decreased", 9, 8, true},
		{"reset to zero", 9, 0, true},
		{"advanced", 9, 10, false},
		{"counter unused", 0, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := WebAuthnUser{User: &models.User{WebAuthnCredentials: []models.WebAuthnCredential{{
				SignCount: tt.persisted,
				RawJSON:   `{"id":"YQ==","publicKey":"Yg==","authenticator":{"signCount":0}}`,
			}}}}
			credentials := u.WebAuthnCredentials()
			if len(credentials) != 1 || string(credentials[0].PublicKey) != "b" {
				t.Fatalf("registration key material was not loaded: %+v", credentials)
			}
			credentials[0].Authenticator.UpdateCounter(tt.asserted)
			if got := credentials[0].Authenticator.CloneWarning; got != tt.wantClone {
				t.Fatalf("CloneWarning = %v, want %v", got, tt.wantClone)
			}
		})
	}
}

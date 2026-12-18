package user

import (
	"testing"

	"webkvm/internal/models"
)

func TestImportPreservesPasswordAndNeverOverwrites(t *testing.T) {
	src, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	created, err := src.Create(models.CreateUserRequest{
		Username: "alvin",
		Password: "Correct-Horse-Battery9!",
		Role:     models.RoleOperator,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := src.Get(created.Username)
	if err != nil {
		t.Fatal(err)
	}

	dst, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ok, err := dst.Import(*rec)
	if err != nil || !ok {
		t.Fatalf("import: created=%v err=%v", ok, err)
	}
	got, valid := dst.Validate("alvin", "Correct-Horse-Battery9!")
	if !valid || got == nil || got.Role != models.RoleOperator {
		t.Fatalf("imported account cannot log in or lost its role: %+v valid=%v", got, valid)
	}

	// An existing local account must win over the imported record.
	other, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Create(models.CreateUserRequest{
		Username: "alvin",
		Password: "Local-Different-Password1!",
		Role:     "viewer",
	}); err != nil {
		t.Fatal(err)
	}
	ok, err = other.Import(*rec)
	if err != nil || ok {
		t.Fatalf("existing account overwritten: created=%v err=%v", ok, err)
	}
	if _, valid := other.Validate("alvin", "Correct-Horse-Battery9!"); valid {
		t.Fatal("remote password replaced the local account")
	}
	if u, valid := other.Validate("alvin", "Local-Different-Password1!"); !valid || u.Role != "viewer" {
		t.Fatal("local account was modified by import")
	}
}

func TestImportRejectsPlaintextOrMissingHash(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Import(models.User{Username: "bob", Role: "operator", PasswordHash: "not-a-hash", Active: true}); err == nil {
		t.Fatal("expected invalid password hash to be rejected")
	}
	if _, err := s.Import(models.User{Username: "bob", Role: "operator", Active: true}); err == nil {
		t.Fatal("expected missing password hash to be rejected")
	}
}

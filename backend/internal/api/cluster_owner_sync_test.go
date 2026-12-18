package api

import (
	"context"
	"testing"

	"webkvm/internal/models"
	"webkvm/internal/nodes"
	"webkvm/internal/user"
)

func TestRestoreMigrationOwnerImportsIntoLocalUserStore(t *testing.T) {
	src, err := user.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := src.Create(models.CreateUserRequest{
		Username: "alvin",
		Password: "Correct-Horse-Battery9!",
		Role:     models.RoleAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	full, err := src.Get(rec.Username)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := user.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{userStore: dst}
	carried := &migrationOwner{Username: "alvin", Record: *full}
	if err := h.restoreMigrationOwner(context.Background(), nodes.Node{Type: nodes.NodeTypeLocal}, carried); err != nil {
		t.Fatal(err)
	}
	u, ok := dst.Validate("alvin", "Correct-Horse-Battery9!")
	if !ok || u == nil || u.Role != models.RoleAdmin {
		t.Fatalf("owner was not imported: %+v ok=%v", u, ok)
	}
}

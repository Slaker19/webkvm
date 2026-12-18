package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"webkvm/internal/models"
	"webkvm/internal/user"
)

func TestSyncUsersHandlerMergesPeerSnapshot(t *testing.T) {
	src, err := user.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src.SetNodeID("peer-a")
	created, err := src.Create(models.CreateUserRequest{
		Username: "bob", Password: "Str0ng-Pass#2026", Role: models.RoleOperator,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := src.Get(created.Username)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := user.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dst.SetNodeID("peer-b")
	h := &Handler{userStore: dst}
	body, _ := json.Marshal([]models.User{*rec})
	req := httptest.NewRequest(http.MethodPost, "/api/users/sync", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User", "admin")
	req.Header.Set("X-Role", models.RoleAdmin)
	rr := httptest.NewRecorder()
	h.SyncUsers(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("sync status=%d body=%s", rr.Code, rr.Body.String())
	}
	if _, ok := dst.Validate("bob", "Str0ng-Pass#2026"); !ok {
		t.Fatal("synced user cannot log in")
	}
}

func TestSyncUsersNowWithoutNodesIsEmpty(t *testing.T) {
	s, err := user.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{userStore: s}
	rr := httptest.NewRecorder()
	h.SyncUsersNow(rr, httptest.NewRequest(http.MethodPost, "/api/users/sync/now", nil))
	if rr.Code != http.StatusOK || !bytes.Contains(rr.Body.Bytes(), []byte(`"synced":[]`)) {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
}

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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

func TestSyncStatusReportsUpgradeRequiredAndPending(t *testing.T) {
	s := &clusterUserSync{kick: make(chan struct{}, 1)}
	now := time.Now().UTC()
	peers := s.recordStatus([]userSyncPeerResult{
		{Node: "old-node", Error: "node API /api/users/sync returned HTTP 405: method not allowed", Pending: true},
		{Node: "ok-node"},
		{Node: "conflict-node", Conflicts: []string{"alice"}, TeamConflicts: []string{"dev"}},
	}, now)
	if len(peers) != 3 {
		t.Fatalf("peers = %d", len(peers))
	}
	if peers[0].Status != "upgrade_required" || peers[0].Code != "peer_upgrade_required" || !peers[0].Pending {
		t.Fatalf("old-node status = %+v", peers[0])
	}
	if peers[1].Status != "ok" || peers[1].Pending {
		t.Fatalf("ok-node status = %+v", peers[1])
	}
	if peers[2].Status != "conflict" {
		t.Fatalf("conflict-node status = %+v", peers[2])
	}
	h := &Handler{userSync: s}
	snap := h.userSyncStatusSnapshot()
	if !snap.LastRun.Equal(now) || !snap.Pending {
		t.Fatalf("snapshot = %+v", snap)
	}
	if len(snap.UpgradeRequired) != 1 || snap.UpgradeRequired[0] != "old-node" {
		t.Fatalf("upgrade required = %+v", snap.UpgradeRequired)
	}
	if len(snap.Conflicts) != 1 || snap.Conflicts[0] != "alice" || len(snap.TeamConflicts) != 1 || snap.TeamConflicts[0] != "dev" {
		t.Fatalf("conflicts = %+v / %+v", snap.Conflicts, snap.TeamConflicts)
	}
}

func TestSyncStatusHandler(t *testing.T) {
	h := &Handler{}
	rr := httptest.NewRecorder()
	h.SyncUsersStatus(rr, httptest.NewRequest(http.MethodGet, "/api/users/sync/status", nil))
	if rr.Code != http.StatusOK || !bytes.Contains(rr.Body.Bytes(), []byte(`"peers":[]`)) {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
}

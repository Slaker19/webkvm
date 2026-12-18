package api

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"webkvm/internal/models"
)

func TestParseRemoteUserSnapshot(t *testing.T) {
	users := []models.User{
		{Username: "alvin", Role: "admin", PasswordHash: "$2a$12$abcdefghijklmnopqrstuu", Active: true, Revision: 3, RevisionNode: "node-a"},
	}
	tombs := []models.User{{Username: "old", Deleted: true, Revision: 4, RevisionNode: "node-a"}}
	uJSON, _ := json.Marshal(users)
	tJSON, _ := json.Marshal(tombs)
	teamsJSON := []byte(`{"version":1,"teams":{"dev":{"name":"dev","members":["alvin"],"description":"d","revision":2,"revision_node":"node-a"}},"retired":["old-team"]}`)
	teamTombsJSON := []byte(`[{"name":"gone","deleted":true,"revision":5,"revision_node":"node-a"}]`)
	out := "/opt/webkvm\n" + base64.StdEncoding.EncodeToString(uJSON) + "\n" + base64.StdEncoding.EncodeToString(tJSON) + "\n" +
		base64.StdEncoding.EncodeToString(teamsJSON) + "\n" + base64.StdEncoding.EncodeToString(teamTombsJSON) + "\n"
	snap, err := parseRemoteUserSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	if snap.DataDir != "/opt/webkvm" || len(snap.Records) != 2 {
		t.Fatalf("snapshot = %+v", snap)
	}
	if snap.Records[0].Username != "alvin" || snap.Records[0].Revision != 3 {
		t.Fatalf("user record lost: %+v", snap.Records[0])
	}
	if !snap.Records[1].Deleted || snap.Records[1].Username != "old" {
		t.Fatalf("tombstone lost: %+v", snap.Records[1])
	}
	if len(snap.Teams) != 3 {
		t.Fatalf("expected dev + old-team tombstone + gone tombstone, got %+v", snap.Teams)
	}
	// Empty files are valid on a fresh node.
	if snap, err := parseRemoteUserSnapshot("/opt/webkvm\n\n\n"); err != nil || len(snap.Records) != 0 || len(snap.Teams) != 0 {
		t.Fatalf("empty snapshot: %+v err=%v", snap, err)
	}
}

func TestParseRemoteNodeAuthAndJWT(t *testing.T) {
	cfg := map[string]any{"values": map[string]any{
		"server.port":     float64(8443),
		"server.tls_cert": "/opt/webkvm/certs/webkvm.crt",
		"server.tls_key":  "/opt/webkvm/certs/webkvm.key",
	}}
	cfgJSON, _ := json.Marshal(cfg)
	key := "0123456789abcdef0123456789abcdef"
	out := "ignored\n" + base64.StdEncoding.EncodeToString(cfgJSON) + "\n" +
		base64.StdEncoding.EncodeToString([]byte(key)) + "\n"
	records := []models.User{{Username: "admin", Role: "admin", Active: true, SessionEpoch: 7}}
	auth, err := parseRemoteNodeAuth(out, "/opt/webkvm", records)
	if err != nil {
		t.Fatal(err)
	}
	if auth.Port != 8443 || !auth.TLS || auth.AdminEpoch != 7 || auth.JWTKey != key {
		t.Fatalf("auth = %+v", auth)
	}
	token, err := mintNodeAdminJWT(key, 7)
	if err != nil || token == "" {
		t.Fatalf("mint jwt: %v", err)
	}
}

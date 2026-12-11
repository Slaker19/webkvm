package backupstore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPBSTargetValidationAndSecrets(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, opts := range []TargetOptions{
		{},
		{Repository: "user@pbs@host:store\n"},
		{Repository: "user@pbs@host:store", BackupID: "../bad"},
		{Repository: "user@pbs@host:store", Fingerprint: "invalid"},
	} {
		if _, err := s.CreateTargetOpts("bad", "", TargetPBS, "", nil, opts); err == nil {
			t.Fatalf("accepted invalid options: %+v", opts)
		}
	}
	opts := TargetOptions{Repository: "user@pbs@host:store", Fingerprint: strings.Repeat("ab", 32), Password: "password-secret", EncryptionKey: "encryption-secret"}
	target, err := s.CreateTargetOpts("pbs", "", TargetPBS, "", nil, opts)
	if err != nil || target.BackupID != "webkvm" {
		t.Fatalf("create: %+v %v", target, err)
	}
	if _, err := s.CreateSchedule("incremental", "0 0 * * *", target.ID, "incremental"); err == nil {
		t.Fatal("accepted incremental schedule")
	}
	data, err := os.ReadFile(filepath.Join(dir, "backup", "targets.json"))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range [][]byte{data, encoded} {
		if strings.Contains(string(body), "password-secret") || strings.Contains(string(body), "encryption-secret") {
			t.Fatal("secret leaked")
		}
	}
	reloaded, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reloaded.GetTarget(target.ID)
	if !ok || got.Secret.Password != opts.Password || got.Secret.EncryptionKey != opts.EncryptionKey {
		t.Fatal("secrets not restored")
	}
	opts.Repository = "invalid repo"
	if _, err := s.UpdateTarget(target.ID, nil, nil, nil, nil, nil, nil, &opts); err == nil {
		t.Fatal("accepted invalid update")
	}
	got, _ = s.GetTarget(target.ID)
	if got.Repository != "user@pbs@host:store" {
		t.Fatal("invalid update changed target")
	}
	bad := `{"version":1,"targets":[{"id":"bad","type":"pbs","repository":"has spaces"}]}`
	if err := os.WriteFile(filepath.Join(dir, "backup", "targets.json"), []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir); err == nil {
		t.Fatal("loaded invalid PBS target")
	}
}

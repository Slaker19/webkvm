package backupstore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPBSClientKeepsSecretsOutOfArgumentsAndErrors(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "args")
	program := filepath.Join(dir, "client")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$TEST_PBS_LOG\"\necho connecting >&2\necho \"Error: no datastore for $PBS_PASSWORD\" >&2\nexit 17\n"
	if err := os.WriteFile(program, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEBKVM_PBS_CLIENT", program)
	t.Setenv("TEST_PBS_LOG", logPath)
	client := pbsClient{repository: "user@pbs@host:store", password: "private-secret"}
	_, err := client.run(time.Second, "snapshot", "list", "host/webkvm", "--output-format", "json")
	if err == nil || !strings.Contains(err.Error(), "17") || !strings.HasSuffix(err.Error(), ": no datastore for ***") || strings.Contains(err.Error(), client.password) {
		t.Fatalf("unexpected error: %v", err)
	}
	args, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(args), client.password) {
		t.Fatal("secret leaked through argv")
	}
}

func TestPBSClientMissingBinary(t *testing.T) {
	t.Setenv("WEBKVM_PBS_CLIENT", filepath.Join(t.TempDir(), "missing"))
	_, err := (pbsClient{}).run(time.Second, "snapshot", "list")
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPBSClientPassesCredentialsInEnvironment(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "client")
	script := "#!/bin/sh\nprintf '%s\\n' \"$PBS_REPOSITORY\" \"$PBS_PASSWORD\" \"$PBS_FINGERPRINT\" \"$PBS_NAMESPACE\" \"$PBS_AUTH_ID\"\n"
	if err := os.WriteFile(program, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEBKVM_PBS_CLIENT", program)
	client := pbsClient{repository: "user@pbs@host:store", password: "secret", fingerprint: "fingerprint", namespace: "ns", authID: "user@pbs"}
	out, err := client.run(time.Second, "snapshot", "list")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out), "user@pbs@host:store\nsecret\nfingerprint\nns\nuser@pbs\n"; got != want {
		t.Fatal("PBS environment did not contain the expected values")
	}
}

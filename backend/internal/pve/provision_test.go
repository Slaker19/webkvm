package pve

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTokenSecretFromOutput(t *testing.T) {
	// The shape `pveum user token add … --output-format json` prints.
	out := `{"full-tokenid":"webkvm-migrate@pve!migrate","info":{"privsep":"0"},"value":"1717ad6c-6c0e-4695-91fa-de5c9cbb5106"}`
	got, err := tokenSecretFromOutput(out)
	if err != nil {
		t.Fatal(err)
	}
	if got != "1717ad6c-6c0e-4695-91fa-de5c9cbb5106" {
		t.Fatalf("got %q", got)
	}

	// Formatting noise around the JSON must not break it.
	if got, err := tokenSecretFromOutput("INFO: something\n" + out + "\n"); err != nil || got == "" {
		t.Fatalf("with noise: %q %v", got, err)
	}
	for _, bad := range []string{"", "no json here", `{"info":{}}`, `{"value":""}`} {
		if _, err := tokenSecretFromOutput(bad); err == nil {
			t.Errorf("accepted %q as a token output", bad)
		}
	}
}

func TestPinKnownHostsReplacesStaleEntry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(path, []byte("other.example ssh-ed25519 AAAAother\npve ssh-ed25519 AAAAold\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	line := "pve ssh-ed25519 AAAAnew"
	if err := pinKnownHosts(path, line); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if strings.Contains(got, "AAAAold") {
		t.Errorf("stale key kept:\n%s", got)
	}
	if !strings.Contains(got, "AAAAnew") {
		t.Errorf("new key missing:\n%s", got)
	}
	if !strings.Contains(got, "other.example") {
		t.Errorf("another host's entry was dropped:\n%s", got)
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("known_hosts is too permissive: %v", fi.Mode().Perm())
	}
}

func TestProvisionRequiresConfirmedFingerprint(t *testing.T) {
	if _, err := Provision(t.Context(), ProvisionOptions{Host: "pve"}); err == nil {
		t.Error("provisioned without a confirmed fingerprint")
	}
}

// Disconnecting must leave the node exactly as it was, including root's
// authorized_keys.
func TestDeprovisionScriptRemovesTheAuthorisedKey(t *testing.T) {
	pub := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI webkvm-cluster"
	script := deprovisionScript(pub)
	for _, want := range []string{
		"user token remove", provisionUser, provisionToken, provisionRole,
		"authorized_keys", "grep -vF", pub,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script does not remove %q:\n%s", want, script)
		}
	}
	// With no key configured it must not wipe the file.
	noKey := deprovisionScript("")
	if !strings.Contains(noKey, `[ -n "$key" ]`) {
		t.Errorf("script without a key could still touch authorized_keys:\n%s", noKey)
	}
}

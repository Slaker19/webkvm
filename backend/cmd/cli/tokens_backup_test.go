package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webkvm/internal/backupcrypt"
)

func stdoutOf(t *testing.T, fn func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	prev := os.Stdout
	os.Stdout = w
	ferr := fn()
	os.Stdout = prev
	_ = w.Close()
	out, _ := io.ReadAll(r)
	if ferr != nil {
		t.Fatalf("command failed: %v", ferr)
	}
	return string(out)
}

func TestTokensCommandsShowWhatTheServerAnswers(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, _ = io.WriteString(w, `{"token":{"id":"abc","name":"ci"},"plain":"wvmb_secreto"}`)
			return
		}
		_, _ = io.WriteString(w, `{"tokens":[{"id":"abc","name":"ci","prefix":"wvmb_1234567","scopes":["read"],"expires_at":"2027-01-01T00:00:00Z"},{"id":"def","name":"old","scopes":null}]}`)
	}))
	defer srv.Close()
	c := newClient(srv.URL, "t", false)

	out := stdoutOf(t, func() error {
		return runTokens(c, []string{"tokens", "create", "ci", "--scope", "read,power", "--ttl", "24"})
	})
	if !strings.Contains(out, "wvmb_secreto") {
		t.Errorf("the new token is not shown: %q", out)
	}
	scopes, _ := body["scopes"].([]any)
	if len(scopes) != 2 || body["ttl_hours"] != float64(24) || body["name"] != "ci" {
		t.Errorf("request = %v", body)
	}
	out = stdoutOf(t, func() error { return runTokens(c, []string{"tokens", "list"}) })
	for _, want := range []string{"abc", "read", "2027-01-01", "never", "full"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}
	for _, bad := range [][]string{{"--scope", "root"}, {"--ttl", "x"}} {
		if err := runTokens(c, append([]string{"tokens", "create", "ci"}, bad...)); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestBackupDecrypt(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "vm.tar.zst")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := backupcrypt.NewWriter(f, "una clave bien larga")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(enc, "contenido")
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	t.Setenv("WEBKVM_BACKUP_PASSPHRASE", "otra clave cualquiera")
	if err := decryptBackup([]string{src}); err == nil {
		t.Fatal("a wrong passphrase was accepted")
	}
	t.Setenv("WEBKVM_BACKUP_PASSPHRASE", "una clave bien larga")
	out := stdoutOf(t, func() error { return decryptBackup([]string{src}) })
	plain := filepath.Join(dir, "decrypted-vm.tar.zst")
	if got, _ := os.ReadFile(plain); string(got) != "contenido" || !strings.Contains(out, plain) {
		t.Fatalf("decrypted = %q, output = %q", got, out)
	}
	if err := decryptBackup([]string{src}); err == nil {
		t.Fatal("an existing file was overwritten")
	}
}

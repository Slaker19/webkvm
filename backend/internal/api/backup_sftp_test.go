package api

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"webkvm/internal/backupstore"
)

func TestBackupTargetSFTPHostKeyBeforePassword(t *testing.T) {
	store, err := backupstore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{backupStore: store}
	signer := newAPISigner(t)
	key := signer.PublicKey()
	pin := key.Type() + " " + ssh.FingerprintSHA256(key)
	wrongPin := ssh.FingerprintSHA256(newAPISigner(t).PublicKey())
	for _, tc := range []struct {
		name     string
		pins     []string
		password string
		message  string
		wantAuth bool
	}{
		{"discovery with password", nil, "test-only", pin, false},
		{"discovery without credentials", nil, "", pin, false},
		{"mismatch", []string{wrongPin}, "test-only", "does not match", false},
		{"match in allowlist", []string{wrongPin, pin}, "test-only", "unable to authenticate", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			deadline := time.Now().Add(5 * time.Second)
			if err := listener.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			authAttempted := make(chan bool, 1)
			go func() {
				attempted := false
				defer func() { authAttempted <- attempted }()
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				if err := conn.SetDeadline(deadline); err != nil {
					return
				}
				cfg := &ssh.ServerConfig{
					PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
						attempted = true
						return nil, os.ErrPermission
					},
				}
				cfg.AddHostKey(signer)
				_, _, _, _ = ssh.NewServerConn(conn, cfg)
			}()

			body, err := json.Marshal(backupTargetCreateRequest{
				Type: "sftp", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port,
				Username: "backup", Password: tc.password, KnownHosts: tc.pins,
			})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			h.TestBackupTarget(rec, httptest.NewRequest(http.MethodPost, "/api/backup/targets/test", bytes.NewReader(body)))
			var result struct {
				OK      bool   `json:"ok"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if rec.Code != http.StatusOK || result.OK || !strings.Contains(result.Message, tc.message) {
				t.Fatalf("expected failure containing %q, got HTTP %d: %s", tc.message, rec.Code, rec.Body)
			}
			if got := <-authAttempted; got != tc.wantAuth {
				t.Errorf("password authentication attempted = %v, want %v", got, tc.wantAuth)
			}
		})
	}
}

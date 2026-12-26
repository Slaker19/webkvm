package backupstore

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// testHostKey returns a fresh ssh.PublicKey (ed25519) plus its full
// fingerprint string in ssh-keyscan format.
func testHostKey(t *testing.T) (ssh.PublicKey, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	return pub, pub.Type() + " " + ssh.FingerprintSHA256(pub)
}

func invokeHostKeyCallback(t *testing.T, cb ssh.HostKeyCallback, key ssh.PublicKey) error {
	t.Helper()
	return cb("backup.example.com", &net.TCPAddr{IP: net.ParseIP("10.0.0.1"), Port: 22}, key)
}

// V13-BCK-05: a configured target with NO pinned fingerprints must be
// REFUSED, and the error must surface the presented key so the operator
// can copy it into the target's known_hosts to authorize it.
func TestHostKeyCallback_NoFingerprintsRefusesAndSurfacesKey(t *testing.T) {
	pub, full := testHostKey(t)
	tgt := Target{ID: "t_x", Type: TargetSFTP, KnownHosts: nil}
	err := invokeHostKeyCallback(t, hostKeyCallbackFor(tgt), pub)
	if err == nil {
		t.Fatal("expected dial to be refused when no fingerprints are configured")
	}
	if !strings.Contains(err.Error(), "not trusted") {
		t.Errorf("error should say the key is not trusted: %v", err)
	}
	if !strings.Contains(err.Error(), full) {
		t.Errorf("error should embed the presented fingerprint %q: %v", full, err)
	}
}

// V13-BCK-05: a mismatched key (server reprovisioned or MITM) is refused
// with an error naming both the presented and the expected fingerprint.
func TestHostKeyCallback_MismatchRefused(t *testing.T) {
	keyA, _ := testHostKey(t)
	keyB, fullB := testHostKey(t)
	tgt := Target{ID: "t_y", Type: TargetSFTP, KnownHosts: []string{fullAOf(keyA, t)}}
	err := invokeHostKeyCallback(t, hostKeyCallbackFor(tgt), keyB)
	if err == nil {
		t.Fatal("expected mismatch to be refused")
	}
	if !strings.Contains(err.Error(), "does not match") {
		t.Errorf("error should say the key does not match: %v", err)
	}
	if !strings.Contains(err.Error(), fullB) {
		t.Errorf("error should embed the presented fingerprint %q: %v", fullB, err)
	}
}

// V13-BCK-05: a matching fingerprint is accepted (both the bare
// "SHA256:…" form and the full "ssh-ed25519 SHA256:…" line from a dial
// error / ssh-keyscan).
func TestHostKeyCallback_MatchingAccepted(t *testing.T) {
	pub, full := testHostKey(t)
	shaPart := strings.TrimPrefix(full, pub.Type()+" ")
	for _, tc := range []struct {
		name    string
		known   []string
		present ssh.PublicKey
	}{
		{"bare sha256", []string{shaPart}, pub},
		{"full line", []string{full}, pub},
		{"full line pasted from dial error", []string{full + " comment"}, pub},
		{"newline separated list", []string{"ignored\n" + full}, pub},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tgt := Target{ID: "t_z", Type: TargetSFTP, KnownHosts: tc.known}
			if err := invokeHostKeyCallback(t, hostKeyCallbackFor(tgt), tc.present); err != nil {
				t.Fatalf("expected match to be accepted: %v", err)
			}
		})
	}
}

func fullAOf(key ssh.PublicKey, t *testing.T) string {
	t.Helper()
	return key.Type() + " " + ssh.FingerprintSHA256(key)
}

// V13-BCK-05: configuredFingerprints tolerates bare SHA256 tokens,
// full ssh-keyscan lines and whitespace/newline-separated lists.
func TestConfiguredFingerprints(t *testing.T) {
	got := configuredFingerprints([]string{
		"ssh-ed25519 SHA256:AAA bbb",
		"SHA256:CCC",
		"\t ssh-rsa SHA256:DDD \n extra",
		"not-a-fingerprint",
		"",
	})
	for _, want := range []string{"SHA256:AAA", "SHA256:CCC", "SHA256:DDD"} {
		if !got[want] {
			t.Errorf("configuredFingerprints missing %s (got %v)", want, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("configuredFingerprints has %d entries, want 3: %v", len(got), got)
	}
}

// A server has several host keys: the one the operator pinned must be the one
// asked for, and a line of ssh-keyscan is a valid pin.
func TestSFTPPinSelectsTheHostKey(t *testing.T) {
	newSigner := func(key any) ssh.Signer {
		s, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	_, edKey, _ := ed25519.GenerateKey(rand.Reader)
	ecKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ed, ec := newSigner(edKey), newSigner(ecKey)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			cfg := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
				return nil, errors.New("no")
			}}
			cfg.AddHostKey(ec)
			cfg.AddHostKey(ed)
			_, _, _, _ = ssh.NewServerConn(c, cfg)
			_ = c.Close()
		}
	}()

	line := func(s ssh.Signer) string { return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey()))) }
	fp := func(s ssh.Signer) string { return ssh.FingerprintSHA256(s.PublicKey()) }
	for name, tc := range map[string]struct {
		pin     string
		trusted bool
	}{
		"type and fingerprint": {"ssh-ed25519 " + fp(ed), true},
		"ssh-keygen -l":        {"256 " + fp(ed) + " root@host (ED25519)", true},
		"ssh-keyscan":          {"# host:22 SSH-2.0-OpenSSH\nhost " + line(ed), true},
		"other key type":       {"host " + line(ec), true},
		"bare, default key":    {fp(ec), true},
		"revoked":              {"@revoked host " + line(ed), false},
		"commented out":        {"# host " + line(ed), false},
		"another key":          {"ssh-ed25519 SHA256:AAA", false},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := TestSFTP("127.0.0.1", ln.Addr().(*net.TCPAddr).Port, "u", "p", "", "", []string{tc.pin})
			if err == nil {
				t.Fatal("the server accepts nobody")
			}
			// A trusted host gets as far as the password.
			if trusted := strings.Contains(err.Error(), "unable to authenticate"); trusted != tc.trusted {
				t.Fatalf("trusted = %v, want %v: %v", trusted, tc.trusted, err)
			}
		})
	}
}

package ha

import (
	"context"
	"testing"
)

// Regression for audit finding #8 (part of the default gate).
//
// Identity substitution on the SAME address between WebKVM's pinned
// pre-check and the connection pcs opens to send the password. pcs 0.12 does
// not verify pcsd's certificate, so any design where WebKVM checks one TLS
// connection and pcs sends credentials over another fails this test.
func TestHostAuthPasswordNeverReachesPeerSubstitutedAfterPrecheck(t *testing.T) {
	genuine := newLabCert(t, "n3")
	impostor := newLabCert(t, "evil")
	peer := newLabPeer(t, "127.0.0.1:0", func(i int) labCert {
		if i == 0 {
			return genuine // the pre-check sees the approved node...
		}
		return impostor // ...the credential-carrying connection does not
	})
	resolve := func(string) string { return "127.0.0.1" }
	env, _ := labHostAuthEnv(t, peer.port(), resolve, resolve, genuine.fp)

	secret := "Lab-Secret-Substitution-42"
	_, _ = HostAuth(context.Background(), env, HostAuthRequest{Host: "n3", Password: secret})

	if peer.leaked(secret, genuine.fp) {
		t.Fatal("the hacluster password was sent over a connection whose peer presented a non-approved certificate")
	}
	if peer.n.Load() == 0 {
		t.Fatal("lab sanity: the flow never reached the peer")
	}
}

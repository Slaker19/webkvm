package ha

import (
	"context"
	"net"
	"testing"
	"time"

	"webkvm/internal/sysutil"
)

// Audit finding #8, localhost lab (see pcsd_lab_test.go). These tests assert
// that secrets never reach a peer presenting a non-approved certificate, by
// inspecting what real TLS peers received, not the order of mock calls.

func labHostAuthEnv(t *testing.T, port string, webkvmResolve, pcsResolve func(string) string, genuineFP string) (ClusterEnv, *joinFakeHost) {
	t.Helper()
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	emptyPinStore(t, env)
	if err := approvePCSDIdentity(env, "n3", genuineFP, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A verified local pcsd so the flow reaches the credential-carrying step.
	localC := newLabCert(t, "n1")
	setupLocalPCSD(t, &env, localC, localC)
	prev := pcsdDialPort
	pcsdDialPort = port
	t.Cleanup(func() { pcsdDialPort = prev })
	env.pcsdDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == net.JoinHostPort("10.0.0.3", port) {
			addr = net.JoinHostPort("127.0.0.1", port)
		}
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
	}
	env.PCSDAuthExchange = nil       // real pinned exchange
	env.PCSDRegisterKnownHosts = nil // real local registration
	env.LookupHost = func(_ context.Context, h string) ([]string, error) { return []string{webkvmResolve(h)}, nil }
	// If any code path still hands the password to pcs, the pcs double sends
	// it the way pcs 0.12 would: resolving on its own, without verification.
	env.Runner = &sysutil.MockCommandRunner{
		Handler:    f.runner().Handler,
		PTYHandler: fakePCSHostAuth(pcsResolve, port),
	}
	return env, f
}

// Destination substitution: WebKVM verifies the IP it resolved, but pcs gets
// only the hostname and resolves it on its own to another peer.
func TestHostAuthPasswordNeverReachesPeerResolvedDifferentlyByPCS(t *testing.T) {
	genuine := newLabCert(t, "n3")
	impostor := newLabCert(t, "evil")
	good := newLabPeer(t, "127.0.0.1:0", func(int) labCert { return genuine })
	evil := newLabPeer(t, "127.0.0.2:"+good.port(), func(int) labCert { return impostor })

	env, _ := labHostAuthEnv(t, good.port(),
		func(string) string { return "10.0.0.3" },  // WebKVM's resolver
		func(string) string { return "127.0.0.2" }, // pcs's own resolver (rebinding)
		genuine.fp)

	secret := "Lab-Secret-Destination-42"
	_, _ = HostAuth(context.Background(), env, HostAuthRequest{Host: "n3", Password: secret})

	if evil.leaked(secret, genuine.fp) {
		t.Fatal("the hacluster password reached a peer pcs resolved independently, which never proved the approved identity")
	}
	if good.n.Load() == 0 {
		t.Fatal("lab sanity: the flow never reached the credential-carrying step")
	}
}

// The token path is pinned per connection: an on-path attacker that answers
// a later connection never receives the token.
func TestProbeTokenNeverReachesSubstitutedPeer(t *testing.T) {
	genuine := newLabCert(t, "n3")
	impostor := newLabCert(t, "evil")
	peer := newLabPeer(t, "127.0.0.1:0", func(i int) labCert {
		if i == 0 {
			return genuine
		}
		return impostor
	})
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	emptyPinStore(t, env)
	if err := approvePCSDIdentity(env, "n3", genuine.fp, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	prev := pcsdDialPort
	pcsdDialPort = peer.port()
	t.Cleanup(func() { pcsdDialPort = prev })

	// First connection reaches the genuine node (lab peer just records bytes).
	_, _ = defaultProbeJoiner(context.Background(), env, "n3", "127.0.0.1")
	// Later connections are answered by the impostor.
	for i := 0; i < 3; i++ {
		if _, err := defaultProbeJoiner(context.Background(), env, "n3", "127.0.0.1"); codedErrorCode(err, "") != CodePCSPinMismatch {
			t.Fatalf("probe against substituted peer: %v", err)
		}
	}
	if peer.leaked("TOK", genuine.fp) {
		t.Fatal("pcsd token reached a peer with a non-approved certificate")
	}
	if !peer.delivered("TOK", genuine.fp) {
		t.Fatal("lab sanity: the genuine peer should have received the token")
	}
}

func TestHostAuthUnresolvableHostFailsClosed(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	_, err := HostAuth(context.Background(), env, HostAuthRequest{Host: "n9", Password: "pw", PCSDFingerprint: testNodeFP("n9")})
	if codedErrorCode(err, "") != CodePCSDUnverified {
		t.Fatalf("expected %s, got %v", CodePCSDUnverified, err)
	}
	if len(f.pcsCalls()) != 0 || len(f.ptyInputs) != 0 {
		t.Fatalf("pcs ran for a host whose address was never verified: %v", f.pcsCalls())
	}
}

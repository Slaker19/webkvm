package ha

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"webkvm/internal/sysutil"
)

// Audit finding #8: the hacluster password is exchanged for a pcsd token by
// WebKVM itself, over the TLS connection pinned to the approved certificate
// (pcs v0.12.1 /remote/auth contract), and the token is registered in the
// local pcsd known-hosts through /remote/known_hosts_change. pcs never
// receives the password.

const labLocalToken = "LOCAL-NODE-TOKEN-1"

type exchangeLab struct {
	env     ClusterEnv
	f       *joinFakeHost
	local   *labPCSD
	localC  labCert
	ptyMu   sync.Mutex
	ptyUsed []string
}

// setupLocalPCSD points env at a local lab pcsd: known-hosts carries the local
// node (n1) with its own token and dest, and PcsdCertPath holds its cert.
func setupLocalPCSD(t *testing.T, env *ClusterEnv, localServed labCert, localOnDisk labCert) *labPCSD {
	t.Helper()
	local := newLabPCSD(t, localServed, "", "", "", labLocalToken)
	local.khPath = env.PcsKnownHosts // standalone pcsd persists known_hosts_change here
	lp, _ := strconv.Atoi(local.port())
	kh := map[string]any{
		"format_version": 1,
		"data_version":   3,
		"known_hosts": map[string]any{
			"n1": map[string]any{"token": labLocalToken, "dest_list": []any{map[string]any{"addr": "127.0.0.1", "port": lp}}},
			"n2": map[string]any{"token": "N2", "dest_list": []any{map[string]any{"addr": "10.0.0.2", "port": 2224}}},
			"n3": map[string]any{"token": "TOK", "dest_list": []any{map[string]any{"addr": "10.0.0.3", "port": 2224}}},
		},
	}
	raw, _ := json.Marshal(kh)
	if err := os.WriteFile(env.PcsKnownHosts, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(filepath.Dir(env.PcsKnownHosts), "pcsd.crt")
	if err := os.WriteFile(certPath, localOnDisk.pem(), 0o600); err != nil {
		t.Fatal(err)
	}
	env.PcsdCertPath = certPath
	return local
}

func newExchangeLab(t *testing.T, remotePort string) *exchangeLab {
	t.Helper()
	l := &exchangeLab{f: newJoinFakeHost()}
	env, _ := testJoinEnv(t, l.f)
	emptyPinStore(t, env)
	l.localC = newLabCert(t, "n1")
	l.local = setupLocalPCSD(t, &env, l.localC, l.localC)
	prev := pcsdDialPort
	pcsdDialPort = remotePort
	t.Cleanup(func() { pcsdDialPort = prev })
	env.pcsdDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == net.JoinHostPort("10.0.0.3", remotePort) {
			addr = net.JoinHostPort("127.0.0.1", remotePort)
		}
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
	}
	env.PCSDAuthExchange = nil       // real pinned exchange
	env.PCSDRegisterKnownHosts = nil // real local registration
	env.LookupHost = func(context.Context, string) ([]string, error) { return []string{"10.0.0.3"}, nil }
	// pcs must never receive the password any more.
	record := func(_ context.Context, name string, _ []byte, args ...string) ([]byte, error) {
		l.ptyMu.Lock()
		l.ptyUsed = append(l.ptyUsed, name+" "+strings.Join(args, " "))
		l.ptyMu.Unlock()
		return []byte("Authorized\n"), nil
	}
	env.Runner = &sysutil.MockCommandRunner{Handler: l.f.runner().Handler, PTYHandler: record, InputHandler: record}
	l.env = env
	return l
}

func (l *exchangeLab) passwordGivenToCommands() []string {
	l.ptyMu.Lock()
	defer l.ptyMu.Unlock()
	return append([]string(nil), l.ptyUsed...)
}

func TestHostAuthExchangesPasswordOverPinnedConnectionAndRegistersToken(t *testing.T) {
	genuine := newLabCert(t, "n3")
	secret := "Lab-Exchange-Secret-7"
	issued := "remote-token-0123456789abcdef"
	remote := newLabPCSD(t, genuine, "hacluster", secret, issued, "")
	l := newExchangeLab(t, remote.port())

	res, err := HostAuth(context.Background(), l.env, HostAuthRequest{
		Host: "n3", Password: secret, PCSDFingerprint: genuine.fp,
	})
	if err != nil {
		t.Fatalf("HostAuth: %v", err)
	}
	if !remote.sawInBody(secret) {
		t.Fatal("the password must reach the genuine pcsd over the pinned connection")
	}
	if used := l.passwordGivenToCommands(); len(used) != 0 {
		t.Fatalf("pcs must not receive the password (its TLS is unverified): %v", used)
	}
	for _, c := range l.f.pcsCalls() {
		if strings.HasPrefix(c, "pcs host auth") {
			t.Fatalf("pcs host auth must not run: %q", c)
		}
	}

	changes := l.local.knownHostsChanges()
	if len(changes) != 1 {
		t.Fatalf("expected one known_hosts_change on the local pcsd, got %d", len(changes))
	}
	var payload struct {
		Add map[string]struct {
			Token    string `json:"token"`
			DestList []struct {
				Addr string `json:"addr"`
				Port int    `json:"port"`
			} `json:"dest_list"`
		} `json:"known_hosts_add"`
		Remove []string `json:"known_hosts_remove"`
	}
	if err := json.Unmarshal([]byte(changes[0]), &payload); err != nil {
		t.Fatalf("data_json: %v", err)
	}
	rp, _ := strconv.Atoi(remote.port())
	got := payload.Add["n3"]
	if got.Token != issued || len(got.DestList) != 1 || got.DestList[0].Addr != "10.0.0.3" || got.DestList[0].Port != rp {
		t.Fatalf("unexpected known_hosts_add: %s", changes[0])
	}
	if payload.Remove == nil || len(payload.Remove) != 0 {
		t.Fatalf("known_hosts_remove must be an empty list: %s", changes[0])
	}
	if l.local.sawInBody(secret) {
		t.Fatal("the password must never be sent to the local pcsd")
	}
	if storedPin(t, l.env, "n3").SHA256 != genuine.fp {
		t.Fatal("identity must be approved after a successful exchange")
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), issued) || strings.Contains(string(raw), secret) {
		t.Fatalf("result leaks a secret: %s", raw)
	}
}

func TestHostAuthImpostorRemoteGetsNoPassword(t *testing.T) {
	genuine := newLabCert(t, "n3")
	impostor := newLabCert(t, "evil")
	secret := "Lab-Impostor-Secret-8"
	remote := newLabPCSD(t, impostor, "hacluster", secret, "stolen", "")
	l := newExchangeLab(t, remote.port())

	_, err := HostAuth(context.Background(), l.env, HostAuthRequest{Host: "n3", Password: secret, PCSDFingerprint: genuine.fp})
	if codedErrorCode(err, "") != CodePCSPinMismatch {
		t.Fatalf("expected %s, got %v", CodePCSPinMismatch, err)
	}
	if remote.conns.Load() == 0 {
		t.Fatal("lab sanity: the flow never reached the remote peer")
	}
	if remote.sawInBody(secret) {
		t.Fatal("password reached a peer presenting a non-approved certificate")
	}
	if len(l.local.knownHostsChanges()) != 0 || storedPin(t, l.env, "n3").SHA256 != "" {
		t.Fatal("nothing may be registered or approved after a mismatch")
	}
}

func TestHostAuthWrongPasswordRegistersNothing(t *testing.T) {
	genuine := newLabCert(t, "n3")
	remote := newLabPCSD(t, genuine, "hacluster", "right-password", "tok-x", "")
	l := newExchangeLab(t, remote.port())

	_, err := HostAuth(context.Background(), l.env, HostAuthRequest{Host: "n3", Password: "wrong-password", PCSDFingerprint: genuine.fp})
	if codedErrorCode(err, "") != "pcs_host_auth_failed" {
		t.Fatalf("expected pcs_host_auth_failed, got %v", err)
	}
	if strings.Contains(err.Error(), "wrong-password") {
		t.Fatalf("password leaked in error: %v", err)
	}
	if len(l.local.knownHostsChanges()) != 0 || storedPin(t, l.env, "n3").SHA256 != "" {
		t.Fatal("a failed authentication must not register a token or approve the identity")
	}
}

func TestHostAuthRejectsRedirectsAndInvalidTokenResponses(t *testing.T) {
	for _, mode := range []string{"redirect", "huge", "badtoken", "status500"} {
		t.Run(mode, func(t *testing.T) {
			genuine := newLabCert(t, "n3")
			secret := "Lab-Invalid-" + mode
			remote := newLabPCSD(t, genuine, "hacluster", secret, "unused", "")
			remote.mode = mode
			l := newExchangeLab(t, remote.port())

			_, err := HostAuth(context.Background(), l.env, HostAuthRequest{Host: "n3", Password: secret, PCSDFingerprint: genuine.fp})
			if err == nil {
				t.Fatal("an invalid pcsd response must fail")
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "tok en") {
				t.Fatalf("secret leaked in error: %v", err)
			}
			if remote.conns.Load() != 1 {
				t.Fatalf("redirects must not be followed: %d connections", remote.conns.Load())
			}
			if len(l.local.knownHostsChanges()) != 0 || storedPin(t, l.env, "n3").SHA256 != "" {
				t.Fatal("an invalid response must not register or approve anything")
			}
		})
	}
}

func TestHostAuthUnverifiedLocalPcsdStopsBeforePassword(t *testing.T) {
	genuine := newLabCert(t, "n3")
	secret := "Lab-Local-Secret-9"
	remote := newLabPCSD(t, genuine, "hacluster", secret, "tok-y", "")
	l := newExchangeLab(t, remote.port())
	// The local pcsd endpoint answers with a certificate that is not the
	// node's own pcsd.crt: the token would go to an unknown peer.
	other := newLabCert(t, "not-n1")
	l.local = setupLocalPCSD(t, &l.env, other, l.localC)

	_, err := HostAuth(context.Background(), l.env, HostAuthRequest{Host: "n3", Password: secret, PCSDFingerprint: genuine.fp})
	if codedErrorCode(err, "") != CodePCSDLocalUnavailable {
		t.Fatalf("expected %s, got %v", CodePCSDLocalUnavailable, err)
	}
	if remote.conns.Load() != 0 || remote.sawInBody(secret) {
		t.Fatal("the remote must not be contacted before the local registration channel is verified")
	}
	if len(l.local.knownHostsChanges()) != 0 {
		t.Fatal("token was registered on an unverified local peer")
	}
}

// The machine changed address: its own entry in known-hosts still has the old
// one, which must not stop it from reaching its own pcsd.
func TestHostAuthWorksAfterTheLocalAddressChanged(t *testing.T) {
	genuine := newLabCert(t, "n3")
	secret := "Lab-Moved-Secret-12"
	remote := newLabPCSD(t, genuine, "hacluster", secret, "remote-token-0123456789abcdef", "")
	l := newExchangeLab(t, remote.port())
	raw, _ := os.ReadFile(l.env.PcsKnownHosts)
	_ = os.WriteFile(l.env.PcsKnownHosts, []byte(strings.Replace(string(raw), "127.0.0.1", "192.0.2.1", 1)), 0o600)

	if _, err := HostAuth(context.Background(), l.env, HostAuthRequest{Host: "n3", Password: secret, PCSDFingerprint: genuine.fp}); err != nil {
		t.Fatalf("HostAuth: %v", err)
	}
	if len(l.local.knownHostsChanges()) != 1 {
		t.Fatal("the token was not registered on the local pcsd")
	}
}

func TestHostAuthWithoutLocalTokenStopsBeforePassword(t *testing.T) {
	genuine := newLabCert(t, "n3")
	secret := "Lab-NoLocal-Secret-10"
	remote := newLabPCSD(t, genuine, "hacluster", secret, "tok-z", "")
	l := newExchangeLab(t, remote.port())
	_ = os.WriteFile(l.env.PcsKnownHosts, []byte(`{"format_version":1,"data_version":1,"known_hosts":{}}`), 0o600)

	_, err := HostAuth(context.Background(), l.env, HostAuthRequest{Host: "n3", Password: secret, PCSDFingerprint: genuine.fp})
	if codedErrorCode(err, "") != CodePCSDLocalUnavailable {
		t.Fatalf("expected %s, got %v", CodePCSDLocalUnavailable, err)
	}
	if remote.conns.Load() != 0 {
		t.Fatal("the remote must not be contacted without a usable local registration channel")
	}
}

func TestHostAuthRegistrationFailureDoesNotApprove(t *testing.T) {
	genuine := newLabCert(t, "n3")
	secret := "Lab-Reg-Secret-11"
	issued := "remote-token-should-not-leak"
	remote := newLabPCSD(t, genuine, "hacluster", secret, issued, "")
	l := newExchangeLab(t, remote.port())
	l.local.cookie = "a-different-token" // local pcsd rejects our token

	_, err := HostAuth(context.Background(), l.env, HostAuthRequest{Host: "n3", Password: secret, PCSDFingerprint: genuine.fp})
	if err == nil {
		t.Fatal("registration failure must fail the request")
	}
	if strings.Contains(err.Error(), issued) || strings.Contains(err.Error(), labLocalToken) {
		t.Fatalf("token leaked in error: %v", err)
	}
	if storedPin(t, l.env, "n3").SHA256 != "" {
		t.Fatal("identity must not be approved when the token could not be registered")
	}
	_ = time.Second
}

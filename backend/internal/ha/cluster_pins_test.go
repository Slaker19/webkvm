package ha

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Audit finding #8: the first pcsd pin must come from an identity the
// administrator approved, never from a connection WebKVM made to learn it.
// These tests assert the security property (no password / no token before an
// approved identity is verified), not the implementation.

// emptyPinStore removes the identities testJoinEnv pre-approves.
func emptyPinStore(t *testing.T, env ClusterEnv) {
	t.Helper()
	if err := os.Remove(pcsdIdentitiesPath(env)); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func storedPin(t *testing.T, env ClusterEnv, host string) PCSDIdentity {
	t.Helper()
	ids, err := loadPCSDIdentities(env)
	if err != nil {
		t.Fatalf("load identities: %v", err)
	}
	return ids[host]
}

type verifyRecorder struct {
	mu    sync.Mutex
	calls []string
}

type exchangeFn = func(context.Context, string, string, string, string, string) (string, error)

func (r *verifyRecorder) wrap(inner exchangeFn) exchangeFn {
	return func(ctx context.Context, host, addr, fp, user, pass string) (string, error) {
		r.mu.Lock()
		r.calls = append(r.calls, host+"@"+addr+"="+fp)
		r.mu.Unlock()
		return inner(ctx, host, addr, fp, user, pass)
	}
}

func colonUpper(fp string) string {
	var parts []string
	for i := 0; i < len(fp); i += 2 {
		parts = append(parts, strings.ToUpper(fp[i:i+2]))
	}
	return "sha256 Fingerprint=" + strings.Join(parts, ":")
}

func TestNormalizePCSDFingerprint(t *testing.T) {
	fp := testNodeFP("n3")
	for _, in := range []string{fp, strings.ToUpper(fp), colonUpper(fp), "SHA256:" + fp, "  " + fp + "\n"} {
		got, err := NormalizePCSDFingerprint(in)
		if err != nil || got != fp {
			t.Fatalf("Normalize(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "zz", fp[:62], fp + "00", strings.Repeat("g", 64)} {
		if _, err := NormalizePCSDFingerprint(in); codedErrorCode(err, "") != CodePCSPinInvalid {
			t.Fatalf("Normalize(%q) err = %v, want %s", in, err, CodePCSPinInvalid)
		}
	}
}

func TestHostAuthWithoutApprovedIdentityFailsBeforeUsingPassword(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	emptyPinStore(t, env)
	rec := &verifyRecorder{}
	env.PCSDAuthExchange = rec.wrap(env.PCSDAuthExchange)

	_, err := HostAuth(context.Background(), env, HostAuthRequest{Host: "n3", Password: "pw"})
	if code := codedErrorCode(err, ""); code != CodePCSPinMissing {
		t.Fatalf("code = %q (%v), want %q", code, err, CodePCSPinMissing)
	}
	if len(f.pcsCalls()) != 0 || len(f.ptyInputs) != 0 || len(f.sent()) != 0 {
		t.Fatalf("password was used without an approved identity: calls=%v sent=%d", f.pcsCalls(), len(f.sent()))
	}
	if len(rec.calls) != 0 {
		t.Fatalf("no connection may be made without an approved identity: %v", rec.calls)
	}
}

func TestHostAuthVerifiesSuppliedFingerprintThenApprovesIt(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	emptyPinStore(t, env)
	rec := &verifyRecorder{}
	env.PCSDAuthExchange = rec.wrap(env.PCSDAuthExchange)

	res, err := HostAuth(context.Background(), env, HostAuthRequest{
		Nodes: []HostAuthNode{
			{Host: "n3", Username: "hacluster", Password: "pw", PCSDFingerprint: colonUpper(testNodeFP("n3"))},
			{Host: "n4", Address: "10.0.0.4", Username: "hacluster", Password: "pw", PCSDFingerprint: testNodeFP("n4")},
		},
	})
	if err != nil {
		t.Fatalf("HostAuth failed: %v", err)
	}
	// Verified on the resolved / given address against the approved value.
	want := []string{"n3@10.0.0.3=" + testNodeFP("n3"), "n4@10.0.0.4=" + testNodeFP("n4")}
	if strings.Join(rec.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("verify calls = %v, want %v", rec.calls, want)
	}
	if len(f.registered) != 2 || len(f.pcsCalls()) != 0 {
		t.Fatalf("expected both tokens registered and no pcs call, got %+v %v", f.registered, f.pcsCalls())
	}
	for _, h := range []string{"n3", "n4"} {
		id := storedPin(t, env, h)
		if id.SHA256 != testNodeFP(h) || id.Source != pcsdIdentitySourceAdmin || id.ApprovedAt.IsZero() {
			t.Fatalf("identity for %s = %+v", h, id)
		}
		if res.PCSDPins[h] != testNodeFP(h) {
			t.Fatalf("result pins = %v", res.PCSDPins)
		}
	}
	info, err := os.Stat(pcsdIdentitiesPath(env))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("identity file mode = %o, want 600", perm)
	}
}

func TestHostAuthUsesStoredApprovalWithoutRefingerprinting(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f) // n3 already approved
	rec := &verifyRecorder{}
	env.PCSDAuthExchange = rec.wrap(env.PCSDAuthExchange)

	if _, err := HostAuth(context.Background(), env, HostAuthRequest{Host: "n3", Password: "pw"}); err != nil {
		t.Fatalf("HostAuth failed: %v", err)
	}
	if len(rec.calls) != 1 || rec.calls[0] != "n3@10.0.0.3="+testNodeFP("n3") {
		t.Fatalf("stored approval must still be verified live: %v", rec.calls)
	}
}

func TestHostAuthMismatchedPeerGetsNoPassword(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	emptyPinStore(t, env)

	// The administrator approves a fingerprint, but the peer answering on
	// that address presents another certificate (impostor / MITM).
	_, err := HostAuth(context.Background(), env, HostAuthRequest{
		Host: "n3", Password: "pw", PCSDFingerprint: testNodeFP("impostor"),
	})
	if code := codedErrorCode(err, ""); code != CodePCSPinMismatch {
		t.Fatalf("code = %q (%v), want %q", code, err, CodePCSPinMismatch)
	}
	if len(f.sent()) != 0 || len(f.pcsCalls()) != 0 || len(f.registered) != 0 {
		t.Fatalf("password sent to a mismatched peer: %v", f.pcsCalls())
	}
	if storedPin(t, env, "n3").SHA256 != "" {
		t.Fatal("a refused fingerprint must not be approved")
	}
}

func TestHostAuthOneUnverifiedHostBlocksEveryHost(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	emptyPinStore(t, env)

	_, err := HostAuth(context.Background(), env, HostAuthRequest{Nodes: []HostAuthNode{
		{Host: "n3", Password: "pw", PCSDFingerprint: testNodeFP("n3")},
		{Host: "n4", Address: "10.0.0.4", Password: "pw", PCSDFingerprint: testNodeFP("other")},
	}})
	if codedErrorCode(err, "") != CodePCSPinMismatch {
		t.Fatalf("expected mismatch, got %v", err)
	}
	// n3 is verified and may have received its own password over its pinned
	// connection; n4's peer did not match, so it never got one, and nothing
	// is registered or approved for any host.
	if len(f.sent()) > 1 {
		t.Fatalf("password delivered to the mismatched host: %v", f.exchangeCalls())
	}
	if len(f.registered) != 0 || storedPin(t, env, "n3").SHA256 != "" {
		t.Fatal("a partial failure must not register tokens nor approve identities")
	}
}

func TestHostAuthUnreachablePcsdFailsClosed(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	env.PCSDAuthExchange = func(context.Context, string, string, string, string, string) (string, error) {
		// What pcsdAuthExchange returns when the pinned dial fails.
		return "", newCodedError(CodePCSDUnverified, "pcsd could not be reached over the pinned connection")
	}
	_, err := HostAuth(context.Background(), env, HostAuthRequest{Host: "n3", Password: "pw"})
	if codedErrorCode(err, "") != CodePCSDUnverified {
		t.Fatalf("expected %s, got %v", CodePCSDUnverified, err)
	}
	if len(f.pcsCalls()) != 0 {
		t.Fatalf("pcs must not run when pcsd cannot be verified: %v", f.pcsCalls())
	}
	if len(f.registered) != 0 {
		t.Fatal("nothing may be registered when pcsd cannot be verified")
	}
}

func TestHostAuthRotationRequiresExplicitConfirmation(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	old := testNodeFP("n3")
	newFP := testNodeFP("n3-renewed")
	// The node's certificate was renewed: the live peer now presents newFP.
	env.PCSDAuthExchange = func(_ context.Context, _, _, fp, _, _ string) (string, error) {
		if fp != newFP {
			return "", newCodedError(CodePCSPinMismatch, "mismatch")
		}
		return "tok-renewed", nil
	}

	// Stored approval is refused by the live peer: no silent re-learning.
	_, err := HostAuth(context.Background(), env, HostAuthRequest{Host: "n3", Password: "pw"})
	if codedErrorCode(err, "") != CodePCSPinMismatch {
		t.Fatalf("stale approval must be a mismatch, got %v", err)
	}
	// A new fingerprint without the rotation flag is refused before any
	// connection or password.
	_, err = HostAuth(context.Background(), env, HostAuthRequest{Host: "n3", Password: "pw", PCSDFingerprint: newFP})
	if codedErrorCode(err, "") != CodePCSPinMismatch {
		t.Fatalf("unconfirmed rotation must be refused, got %v", err)
	}
	if len(f.registered) != 0 || storedPin(t, env, "n3").SHA256 != old {
		t.Fatalf("refused rotation changed state: registered=%d pin=%+v", len(f.registered), storedPin(t, env, "n3"))
	}

	if _, err := HostAuth(context.Background(), env, HostAuthRequest{
		Host: "n3", Password: "pw", PCSDFingerprint: newFP, RotatePCSDPin: true,
	}); err != nil {
		t.Fatalf("confirmed rotation failed: %v", err)
	}
	id := storedPin(t, env, "n3")
	if id.SHA256 != newFP || id.PreviousSHA256 != old {
		t.Fatalf("rotation not recorded: %+v", id)
	}
}

func TestHostAuthFailureDoesNotApproveFingerprint(t *testing.T) {
	f := newJoinFakeHost()
	f.authFailOut = "Error: Unable to authenticate"
	env, _ := testJoinEnv(t, f)
	emptyPinStore(t, env)

	_, err := HostAuth(context.Background(), env, HostAuthRequest{Host: "n3", Password: "pw", PCSDFingerprint: testNodeFP("n3")})
	if codedErrorCode(err, "") != "pcs_host_auth_failed" {
		t.Fatalf("expected pcs failure, got %v", err)
	}
	if storedPin(t, env, "n3").SHA256 != "" {
		t.Fatal("fingerprint must be approved only after authentication succeeds")
	}
}

func TestHostAuthRejectsMalformedFingerprintBeforeAnything(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	_, err := HostAuth(context.Background(), env, HostAuthRequest{Host: "n3", Password: "pw", PCSDFingerprint: "not-a-hash"})
	if codedErrorCode(err, "") != CodePCSPinInvalid {
		t.Fatalf("expected %s, got %v", CodePCSPinInvalid, err)
	}
	if len(f.pcsCalls()) != 0 || len(f.sent()) != 0 {
		t.Fatalf("password used with a malformed fingerprint: %v", f.pcsCalls())
	}
}

func TestApprovePCSDIdentityConcurrentWritersLoseNothing(t *testing.T) {
	env := ClusterEnv{DataDir: t.TempDir()}
	const n = 32
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h := "node" + strconv.Itoa(i)
			errs <- approvePCSDIdentity(env, h, testNodeFP(h), "", false, time.Now())
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("approve: %v", err)
		}
	}
	ids, err := loadPCSDIdentities(env)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != n {
		t.Fatalf("lost updates: %d of %d identities stored", len(ids), n)
	}
	for i := 0; i < n; i++ {
		h := "node" + strconv.Itoa(i)
		if ids[h].SHA256 != testNodeFP(h) {
			t.Fatalf("identity for %s = %+v", h, ids[h])
		}
	}
}

func TestApprovePCSDIdentityConcurrentRotationsHaveOneWinner(t *testing.T) {
	env := ClusterEnv{DataDir: t.TempDir()}
	old := testNodeFP("n3")
	if err := approvePCSDIdentity(env, "n3", old, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	const n = 8
	var wg sync.WaitGroup
	var wins, conflicts atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := approvePCSDIdentity(env, "n3", testNodeFP("rot"+strconv.Itoa(i)), old, true, time.Now())
			switch codedErrorCode(err, "") {
			case "":
				if err == nil {
					wins.Add(1)
				}
			case CodePCSPinConflict:
				conflicts.Add(1)
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != n-1 {
		t.Fatalf("wins=%d conflicts=%d, want 1 and %d", wins.Load(), conflicts.Load(), n-1)
	}
	if id := storedPin(t, env, "n3"); id.PreviousSHA256 != old {
		t.Fatalf("winner must replace the observed value: %+v", id)
	}
}

func TestCorruptIdentityStoreFailsClosedAndIsNotOverwritten(t *testing.T) {
	env := ClusterEnv{DataDir: t.TempDir()}
	path := pcsdIdentitiesPath(env)
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := approvedPCSDPin(env, "n3"); codedErrorCode(err, "") != CodePCSPinMissing {
		t.Fatalf("corrupt store must fail closed, got %v", err)
	}
	if err := approvePCSDIdentity(env, "n3", testNodeFP("n3"), "", false, time.Now()); err == nil {
		t.Fatal("a corrupt store must not be silently replaced")
	}
	if raw, _ := os.ReadFile(path); string(raw) != "{corrupt" {
		t.Fatalf("corrupt store was overwritten: %q", raw)
	}

	// Entries not approved by an administrator are ignored.
	st := pcsdIdentityStore{Version: pcsdIdentitiesVersion, Hosts: map[string]PCSDIdentity{
		"n3": {SHA256: testNodeFP("n3"), Source: "learned"},
	}}
	raw, _ := json.Marshal(st)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if fp, err := approvedPCSDPin(env, "n3"); fp != "" || codedErrorCode(err, "") != CodePCSPinMissing {
		t.Fatalf("non-admin entry must not be trusted, got %q %v", fp, err)
	}
}

// pcsdTestServer is a TLS server standing in for pcsd. It counts TCP
// connections and records every token it receives.
type pcsdTestServer struct {
	srv    *httptest.Server
	conns  atomic.Int32
	mu     sync.Mutex
	tokens []string
}

func newPCSDTestServer(t *testing.T) *pcsdTestServer {
	t.Helper()
	p := &pcsdTestServer{}
	p.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("token"); err == nil {
			p.mu.Lock()
			p.tokens = append(p.tokens, c.Value)
			p.mu.Unlock()
		}
		if r.URL.Path == "/remote/check_host" {
			_, _ = w.Write([]byte(`{"services":{"pcsd":{"running":true,"version":"0.12.1"},` +
				`"corosync":{"running":false,"version":"3.1.9"},"pacemaker":{"running":false,"version":"3.0.1"}},` +
				`"cluster_configuration_exists":false}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	p.srv.Config.ErrorLog = log.New(io.Discard, "", 0) // expected handshake refusals
	p.srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			p.conns.Add(1)
		}
	}
	p.srv.StartTLS()
	t.Cleanup(p.srv.Close)

	u, err := url.Parse(p.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	prev := pcsdDialPort
	pcsdDialPort = u.Port()
	t.Cleanup(func() { pcsdDialPort = prev })
	return p
}

func (p *pcsdTestServer) fingerprint() string {
	sum := sha256.Sum256(p.srv.Certificate().Raw)
	return hex.EncodeToString(sum[:])
}

func (p *pcsdTestServer) certPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.srv.Certificate().Raw}))
}

func (p *pcsdTestServer) tokenCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.tokens)
}

// writeLegacyInstall reproduces what an earlier release left on disk: a pin
// learned on first use in pcsd-pins.json and a pcs known-hosts entry with a
// token and the ssl_cert older pcs releases wrote.
func writeLegacyInstall(t *testing.T, env ClusterEnv, fp, certPEM string) {
	t.Helper()
	legacy, _ := json.Marshal(map[string]string{"n3": fp})
	if err := os.WriteFile(filepath.Join(env.DataDir, legacyPCSDPinsFile), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	kh := `{"known_hosts":{"n1":{},"n2":{},"n3":{"token":"TOK-n3","ssl_cert":` + strconv.Quote(certPEM) + `}}}`
	if err := os.WriteFile(env.PcsKnownHosts, []byte(kh), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestProbeJoinerWithoutApprovedIdentityNeverContactsPcsd(t *testing.T) {
	p := newPCSDTestServer(t)
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	emptyPinStore(t, env)
	// Upgrade from a previous release: legacy pins exist and even match.
	writeLegacyInstall(t, env, p.fingerprint(), p.certPEM())
	legacyBefore, _ := os.ReadFile(filepath.Join(env.DataDir, legacyPCSDPinsFile))

	_, err := defaultProbeJoiner(context.Background(), env, "n3", "127.0.0.1")
	if code := codedErrorCode(err, ""); code != CodePCSPinMissing {
		t.Fatalf("code = %q (%v), want %q", code, err, CodePCSPinMissing)
	}
	if c := p.conns.Load(); c != 0 || p.tokenCount() != 0 {
		t.Fatalf("pcsd was contacted without an approved identity: conns=%d tokens=%d", c, p.tokenCount())
	}
	// Legacy pins are reported, never trusted, and left untouched.
	if LegacyPCSDPins(env)["n3"] != p.fingerprint() {
		t.Fatalf("legacy pin not reported: %v", LegacyPCSDPins(env))
	}
	if PCSDPinStatus(env, []string{"n3"})["n3"] {
		t.Fatal("a legacy pin must not count as approved")
	}
	if after, _ := os.ReadFile(filepath.Join(env.DataDir, legacyPCSDPinsFile)); string(after) != string(legacyBefore) {
		t.Fatal("legacy pin file must not be modified")
	}
}

func TestProbeJoinerMismatchNeverSendsToken(t *testing.T) {
	p := newPCSDTestServer(t)
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	emptyPinStore(t, env)
	writeLegacyInstall(t, env, p.fingerprint(), p.certPEM())
	if err := approvePCSDIdentity(env, "n3", testNodeFP("the-real-n3"), "", false, time.Now()); err != nil {
		t.Fatal(err)
	}

	_, err := defaultProbeJoiner(context.Background(), env, "n3", "127.0.0.1")
	if code := codedErrorCode(err, ""); code != CodePCSPinMismatch {
		t.Fatalf("code = %q (%v), want %q", code, err, CodePCSPinMismatch)
	}
	if p.tokenCount() != 0 {
		t.Fatal("the pcsd token reached a peer that does not match the approved identity")
	}
}

// Full migration path over real TLS: legacy install, explicit approval through
// the assisted flow (fingerprint read on the node, password exchanged over the
// pinned connection, token registered on the local pcsd), then the probe sends
// the token over the pinned connection.
func TestLegacyInstallMigratesOnlyThroughExplicitApproval(t *testing.T) {
	genuine := newLabCert(t, "n3")
	secret := "Lab-Migration-Secret"
	issued := "migrated-token-42"
	remote := newLabPCSD(t, genuine, "hacluster", secret, issued, "")
	l := newExchangeLab(t, remote.port())
	env := l.env
	// Earlier release left a TOFU pin (matching, even) and pcs's ssl_cert.
	legacy, _ := json.Marshal(map[string]string{"n3": genuine.fp})
	if err := os.WriteFile(filepath.Join(env.DataDir, legacyPCSDPinsFile), legacy, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := HostAuth(context.Background(), env, HostAuthRequest{
		Host: "n3", Password: secret,
	}); codedErrorCode(err, "") != CodePCSPinMissing {
		t.Fatalf("legacy pin must not authorize HostAuth, got %v", err)
	}
	if remote.conns.Load() != 0 {
		t.Fatal("nothing may be contacted before approval")
	}

	if _, err := HostAuth(context.Background(), env, HostAuthRequest{
		Host: "n3", Password: secret, PCSDFingerprint: genuine.fp,
	}); err != nil {
		t.Fatalf("explicit approval failed: %v", err)
	}
	if len(l.local.knownHostsChanges()) != 1 {
		t.Fatal("the token must be registered on the local pcsd")
	}

	// The lab cannot prove that a real pcsd persists known_hosts_change; here
	// the file is written as pcsd would store it (pcs/common/host.py format)
	// so the probe leg can be exercised over the pinned connection.
	rp, _ := strconv.Atoi(remote.port())
	kh, _ := json.Marshal(map[string]any{"format_version": 1, "data_version": 4, "known_hosts": map[string]any{
		"n3": map[string]any{"token": issued, "dest_list": []any{map[string]any{"addr": "127.0.0.1", "port": rp}}},
	}})
	if err := os.WriteFile(env.PcsKnownHosts, kh, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := defaultProbeJoiner(context.Background(), env, "n3", "127.0.0.1")
	if err != nil || res.PCSVersion != "0.12.1" {
		t.Fatalf("probe after approval = %+v, %v", res, err)
	}
	if !remote.sawCookie(issued) {
		t.Fatal("expected the token over the pinned connection")
	}
}

func TestVerifyPCSDIdentityRealHandshake(t *testing.T) {
	p := newPCSDTestServer(t)
	ctx := context.Background()
	if err := verifyPCSDIdentity(ctx, "127.0.0.1", p.fingerprint()); err != nil {
		t.Fatalf("matching identity: %v", err)
	}
	if err := verifyPCSDIdentity(ctx, "127.0.0.1", testNodeFP("x")); codedErrorCode(err, "") != CodePCSPinMismatch {
		t.Fatalf("wrong identity: %v", err)
	}
	if err := verifyPCSDIdentity(ctx, "127.0.0.1", ""); codedErrorCode(err, "") != CodePCSPinMissing {
		t.Fatalf("empty identity must refuse every peer: %v", err)
	}
	if p.tokenCount() != 0 {
		t.Fatal("verification sent application data")
	}
}

func TestPCSDPinStatusCountsOnlyApprovedIdentities(t *testing.T) {
	p := newPCSDTestServer(t)
	env := ClusterEnv{DataDir: t.TempDir(), PcsKnownHosts: filepath.Join(t.TempDir(), "known-hosts")}
	if err := approvePCSDIdentity(env, "n1", testNodeFP("n1"), "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	kh := fmt.Sprintf(`{"known_hosts":{"n2":{"ssl_cert":%s},"n3":{"token":"t"}}}`, strconv.Quote(p.certPEM()))
	if err := os.WriteFile(env.PcsKnownHosts, []byte(kh), 0o600); err != nil {
		t.Fatal(err)
	}
	got := PCSDPinStatus(env, []string{"n1", "n2", "n3"})
	if !got["n1"] || got["n2"] || got["n3"] {
		t.Fatalf("status = %v, want only n1 approved", got)
	}
	if LegacyPCSDPins(env)["n2"] != p.fingerprint() {
		t.Fatal("known-hosts ssl_cert should be reported as a legacy candidate")
	}
}

func TestVerifyTargetCannotRejoinToleratesMissingPin(t *testing.T) {
	// A missing pin is a verification limitation, not a failed removal: the
	// target is already out of the cluster by the time this runs.
	env := ClusterEnv{
		ProbeJoiner: func(context.Context, string, string) (JoinerProbeResult, error) {
			return JoinerProbeResult{}, newCodedError(CodePCSPinMissing, "no pin")
		},
	}

	note, err := verifyTargetCannotRejoin(context.Background(), env, "n3", "10.0.0.3")
	if err != nil {
		t.Fatalf("removal must not fail on a missing pin, got %v", err)
	}
	if note == "" {
		t.Fatal("expected a note explaining the target could not be verified")
	}
}

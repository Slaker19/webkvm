package ha

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// pcs 0.12 never writes ssl_cert into known-hosts, so WebKVM must learn the
// pcsd certificate when the operator authenticates the node. These tests pin
// that contract: the pin is recorded at auth, preferred over known-hosts, and
// its absence fails closed.
func TestHostAuthPinsPCSDCertificateOfEveryHost(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)

	var fetched []string
	env.FetchPCSDCert = func(_ context.Context, host, addr string) (string, error) {
		fetched = append(fetched, host+"@"+addr)
		return "fp-" + host, nil
	}

	if _, err := HostAuth(context.Background(), env, HostAuthRequest{
		Nodes: []HostAuthNode{
			{Host: "n3", Username: "hacluster", Password: "pw"},
			{Host: "n4", Address: "10.0.0.4", Username: "hacluster", Password: "pw"},
		},
	}); err != nil {
		t.Fatalf("HostAuth failed: %v", err)
	}

	got := loadPCSDPins(env)
	if got["n3"] != "fp-n3" || got["n4"] != "fp-n4" {
		t.Fatalf("expected pins for n3 and n4, got %v", got)
	}
	// The resolved address is used when the request carries none.
	if len(fetched) != 2 || fetched[0] != "n3@10.0.0.3" || fetched[1] != "n4@10.0.0.4" {
		t.Fatalf("unexpected fetch targets: %v", fetched)
	}

	info, err := os.Stat(filepath.Join(env.DataDir, "pcsd-pins.json"))
	if err != nil {
		t.Fatalf("pin file missing: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("pin file mode = %o, want 600", perm)
	}
}

func TestHostAuthFailsWhenCertificateCannotBePinned(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	env.FetchPCSDCert = func(context.Context, string, string) (string, error) {
		return "", errors.New("connection refused")
	}

	_, err := HostAuth(context.Background(), env, HostAuthRequest{
		Host: "n3", Username: "hacluster", Password: "pw",
	})
	if err == nil {
		t.Fatal("expected auth to fail when the pcsd certificate cannot be pinned")
	}
	if code := codedErrorCode(err, ""); code != CodePCSPinMissing {
		t.Fatalf("code = %q, want %q", code, CodePCSPinMissing)
	}
}

func TestPinnedReauthenticationRotatesThePin(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)

	env.FetchPCSDCert = func(context.Context, string, string) (string, error) { return "old-fp", nil }
	if err := pinPCSDHost(context.Background(), env, "n3", "10.0.0.3"); err != nil {
		t.Fatalf("first pin: %v", err)
	}
	env.FetchPCSDCert = func(context.Context, string, string) (string, error) { return "new-fp", nil }
	if err := pinPCSDHost(context.Background(), env, "n3", "10.0.0.3"); err != nil {
		t.Fatalf("second pin: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(env.DataDir, "pcsd-pins.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pins map[string]string
	if err := json.Unmarshal(raw, &pins); err != nil {
		t.Fatalf("pin file is not valid JSON: %v", err)
	}
	if pins["n3"] != "new-fp" {
		t.Fatalf("pin was not rotated, got %v", pins)
	}
}

func TestPCSDPinPrefersOwnStoreOverKnownHosts(t *testing.T) {
	env := ClusterEnv{DataDir: t.TempDir()}
	if err := savePCSDPin(env, "n3", "own-fp"); err != nil {
		t.Fatal(err)
	}

	certPEM := "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
	if got := pcsdPinFor(env, "n3", certPEM); got != "own-fp" {
		t.Fatalf("expected the stored pin, got %q", got)
	}
	// A host without a stored pin still falls back to older pcs behaviour.
	if got := pcsdPinFor(env, "n4", ""); got != "" {
		t.Fatalf("expected no pin, got %q", got)
	}
}

func TestProbeJoinerFailsClosedWhenThePinCannotBeLearned(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	// known-hosts has a token but no ssl_cert, exactly like pcs 0.12.
	env.FetchPCSDCert = func(context.Context, string, string) (string, error) {
		return "", errors.New("connection refused")
	}

	_, err := defaultProbeJoiner(context.Background(), env, "n3", "10.0.0.3")
	if err == nil {
		t.Fatal("expected the probe to fail closed when the pin cannot be learned")
	}
	if code := codedErrorCode(err, ""); code != CodePCSPinMissing {
		t.Fatalf("code = %q, want %q", code, CodePCSPinMissing)
	}
}

func TestEnsurePCSDPinLearnsOnceThenReusesIt(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)

	fetches := 0
	env.FetchPCSDCert = func(context.Context, string, string) (string, error) {
		fetches++
		return "learned-fp", nil
	}

	fp, err := ensurePCSDPin(context.Background(), env, "n3", "10.0.0.3", "")
	if err != nil || fp != "learned-fp" {
		t.Fatalf("first call = %q, %v", fp, err)
	}
	fp, err = ensurePCSDPin(context.Background(), env, "n3", "10.0.0.3", "")
	if err != nil || fp != "learned-fp" {
		t.Fatalf("second call = %q, %v", fp, err)
	}
	if fetches != 1 {
		t.Fatalf("pin was re-fetched %d times, want 1", fetches)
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

func TestPCSDPinStatusReportsBothPinSources(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))

	env := ClusterEnv{DataDir: t.TempDir(), PcsKnownHosts: filepath.Join(t.TempDir(), "known-hosts")}
	if err := savePCSDPin(env, "n1", "own-fp"); err != nil {
		t.Fatal(err)
	}
	kh := `{"known_hosts":{"n2":{"ssl_cert":` + strconv.Quote(certPEM) + `},"n3":{"token":"t"}}}`
	if err := os.WriteFile(env.PcsKnownHosts, []byte(kh), 0o600); err != nil {
		t.Fatal(err)
	}

	got := PCSDPinStatus(env, []string{"n1", "n2", "n3"})
	if !got["n1"] {
		t.Fatal("n1 pinned in the store must report true")
	}
	if !got["n2"] {
		t.Fatal("n2 pinned via known-hosts ssl_cert must report true")
	}
	if got["n3"] {
		t.Fatal("n3 has only a token and must report false")
	}
}

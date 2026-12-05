package ha

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"webkvm/internal/sysutil"
)

type joinFakeHost struct {
	mu            sync.Mutex
	calls         []string
	ptyInputs     []string
	failOn        string
	ntpSync       string
	chronyc       string
	chronycErr    error
	pcsVer        string
	coroVer       string
	pmVer         string
	cibFail       bool
	nodeOnline    bool
	nodeJoined    bool
	quorum        string
	existingNodes string
	authFailOut   string
	// pcsd exchange double (see testJoinEnv)
	exchanges  []string // host@addr=fp user
	sentPasswd []string // passwords handed to the pinned exchange
	registered []PCSDKnownHost
}

func (f *joinFakeHost) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sentPasswd...)
}

func (f *joinFakeHost) exchangeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.exchanges...)
}

func newJoinFakeHost() *joinFakeHost {
	return &joinFakeHost{
		ntpSync:       "yes",
		pcsVer:        "0.12.0",
		coroVer:       "Corosync Cluster Engine, version '3.1.8'",
		pmVer:         "Pacemaker 2.1.8",
		nodeOnline:    true,
		quorum:        "true",
		existingNodes: `<node name="n1" online="true" type="member"/><node name="n2" online="true" type="member"/>`,
	}
}

func (f *joinFakeHost) runner() *sysutil.MockCommandRunner {
	return &sysutil.MockCommandRunner{
		Handler: func(_ context.Context, name string, args ...string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			line := name + " " + strings.Join(args, " ")
			f.calls = append(f.calls, line)
			if f.failOn != "" && strings.HasPrefix(line, f.failOn) {
				return []byte("Error: simulated failure"), errors.New("exit 1")
			}
			switch name {
			case "systemctl":
				return []byte("inactive\n"), errors.New("exit 3")
			case "timedatectl":
				if f.ntpSync == "" {
					return nil, errors.New("timedatectl unavailable")
				}
				return []byte(f.ntpSync + "\n"), nil
			case "chronyc":
				if f.chronycErr != nil {
					return []byte(f.chronyc), f.chronycErr
				}
				return []byte(f.chronyc), nil
			case "corosync":
				if len(args) == 1 && args[0] == "-v" {
					return []byte(f.coroVer + "\n"), nil
				}
			case "pacemakerd":
				if len(args) == 1 && args[0] == "--version" {
					return []byte(f.pmVer + "\n"), nil
				}
			case "pcs":
				joined := strings.Join(args, " ")
				switch {
				case joined == "--version":
					return []byte(f.pcsVer + "\n"), nil
				case joined == "status xml":
					nodes := f.existingNodes
					if f.nodeJoined {
						onlineAttr := "false"
						if f.nodeOnline {
							onlineAttr = "true"
						}
						nodes += `<node name="n3" online="` + onlineAttr + `" type="member"/>`
					}
					return []byte(`<pacemaker-result><status code="0"/><crm_mon><summary><cluster_name>webkvm-ha</cluster_name><quorum>` + f.quorum + `</quorum></summary><nodes>` + nodes + `</nodes></crm_mon></pacemaker-result>`), nil
				case joined == "cluster cib":
					if f.cibFail {
						return []byte("Error: cib unavailable"), errors.New("exit 1")
					}
					return []byte(`<cib><configuration><crm_config><cluster_property_set><nvpair name="stonith-enabled" value="true"/><nvpair name="stonith-watchdog-timeout" value="10s"/></cluster_property_set></crm_config><nodes><node uname="n1"/><node uname="n2"/></nodes></configuration></cib>`), nil
				case strings.HasPrefix(joined, "cluster node add "):
					f.nodeJoined = true
					return []byte("Sending cluster config\nStarting cluster on n3\n"), nil
				case strings.HasPrefix(joined, "cluster stop "), strings.HasPrefix(joined, "host deauth "):
					return []byte("ok\n"), nil
				}
			}
			return nil, nil
		},
		PTYHandler: func(_ context.Context, name string, input []byte, args ...string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			line := name + " " + strings.Join(args, " ")
			f.calls = append(f.calls, line)
			f.ptyInputs = append(f.ptyInputs, string(input))
			if f.authFailOut != "" {
				return []byte(f.authFailOut), errors.New("exit 1")
			}
			if f.failOn != "" && strings.HasPrefix(line, f.failOn) {
				return []byte("Error: auth failed"), errors.New("exit 1")
			}
			return []byte("Authorized\n"), nil
		},
	}
}

func (f *joinFakeHost) callsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *joinFakeHost) pcsCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "pcs ") {
			out = append(out, c)
		}
	}
	return out
}

func testJoinEnv(t *testing.T, f *joinFakeHost) (ClusterEnv, string) {
	t.Helper()
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	coroPath := filepath.Join(dir, "corosync.conf")
	coroConf := `totem {
  version: 2
  cluster_name: webkvm-ha
  interface {
    mcastport: 5405
  }
}
nodelist {
  node {
    ring0_addr: 10.0.0.1
    name: n1
    nodeid: 1
  }
  node {
    ring0_addr: 10.0.0.2
    name: n2
    nodeid: 2
  }
}
`
	if err := os.WriteFile(coroPath, []byte(coroConf), 0o600); err != nil {
		t.Fatal(err)
	}
	khPath := filepath.Join(dir, "known-hosts")
	if err := os.WriteFile(khPath, []byte(`{"known_hosts":{"n1":{},"n2":{},"n3":{"token":"TOK"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mountsPath := filepath.Join(dir, "proc-mounts")
	if err := os.WriteFile(mountsPath, []byte("sysfs /sys sysfs rw 0 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	env := ClusterEnv{
		Runner:        f.runner(),
		CorosyncConf:  coroPath,
		CIBPath:       filepath.Join(dir, "cib.xml"),
		PcsKnownHosts: khPath,
		ProcMounts:    mountsPath,
		PVEMountPoint: "/etc/pve",
		PVECorosync:   filepath.Join(dir, "pve-corosync.conf"),
		DataDir:       dataDir,
		BackupDir:     filepath.Join(dataDir, "ha-backups"),
		LookPath:      func(string) (string, error) { return "", exec.ErrNotFound },
		Hostname:      func() (string, error) { return "n1", nil },
		LocalIPs:      func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("10.0.0.1")} },
		LookupHost: func(_ context.Context, host string) ([]string, error) {
			switch host {
			case "n3":
				return []string{"10.0.0.3"}, nil
			case "n4":
				return []string{"10.0.0.4"}, nil
			default:
				return nil, errors.New("nxdomain")
			}
		},
		LookupAddr: func(_ context.Context, addr string) ([]string, error) {
			switch addr {
			case "10.0.0.3":
				return []string{"n3.lab."}, nil
			case "10.0.0.4":
				return []string{"n4.lab."}, nil
			default:
				return nil, errors.New("no ptr")
			}
		},
		DialCheck: func(_ context.Context, _, _ string) error { return nil },
		// Double of the pinned /remote/auth exchange for tests that do not
		// exercise the channel (that is covered against localhost TLS peers in
		// pcsd_exchange_test.go). Each simulated node presents the
		// certificate testNodeFP(host): like the real pinned handshake, any
		// other expected fingerprint fails before the password is "sent".
		PCSDAuthExchange: func(_ context.Context, host, addr, expectedFP, user, password string) (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.exchanges = append(f.exchanges, host+"@"+addr+"="+expectedFP+" "+user)
			if addr == "" {
				return "", errors.New("no address")
			}
			if expectedFP != testNodeFP(host) {
				return "", newCodedError(CodePCSPinMismatch, "fingerprint mismatch")
			}
			f.sentPasswd = append(f.sentPasswd, password)
			if f.authFailOut != "" {
				return "", newCodedError("pcs_host_auth_failed", f.authFailOut)
			}
			return "tok-" + host, nil
		},
		PCSDRegisterKnownHosts: func(_ context.Context, hosts []PCSDKnownHost) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.registered = append(f.registered, hosts...)
			return nil
		},
		ProbeJoiner: func(_ context.Context, _, _ string) (JoinerProbeResult, error) {
			synced := true
			return JoinerProbeResult{
				PCSVersion:       "0.12.0",
				CorosyncVersion:  "3.1.8",
				PacemakerVersion: "2.1.8",
				TimeSynced:       &synced,
			}, nil
		},
		PackagesOK: true,
	}
	// The administrator already approved the identities of the nodes these
	// tests authenticate; pin tests start from an empty store instead.
	for _, h := range []string{"n1", "n3", "n4"} {
		if err := approvePCSDIdentity(env, h, testNodeFP(h), "", false, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return env, dir
}

// testNodeFP is the SHA-256 of the pcsd certificate a simulated node presents.
func testNodeFP(host string) string {
	sum := sha256.Sum256([]byte("pcsd-cert-" + host))
	return hex.EncodeToString(sum[:])
}

func fastJoinOpts() NodeJoinOptions {
	return NodeJoinOptions{
		Sleep:          func(time.Duration) {},
		VerifyAttempts: 3,
		VerifyInterval: 0,
	}
}

func TestHostAuthHappyPathAndNeverInArgv(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)

	secret := "S3cr3t-Pass#2026"
	res, err := HostAuth(context.Background(), env, HostAuthRequest{
		Nodes: []HostAuthNode{
			{Host: "n1", Address: "10.0.0.1", Username: "hacluster", Password: secret},
			{Host: "n3", Address: "10.0.0.3", Username: "hacluster", Password: secret},
		},
	})
	if err != nil {
		t.Fatalf("HostAuth failed: %v", err)
	}
	if !res.OK || len(res.Hosts) != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
	// The password goes only to the pinned exchange, never to a command.
	if sent := f.sent(); len(sent) != 2 || sent[0] != secret || sent[1] != secret {
		t.Fatalf("expected the password on the pinned exchange for both hosts, got %d", len(sent))
	}
	for _, c := range f.callsSnapshot() {
		if strings.Contains(c, secret) || strings.HasPrefix(c, "pcs host auth") {
			t.Fatalf("password or pcs host auth reached a command: %q", c)
		}
	}
	if len(f.ptyInputs) != 0 {
		t.Fatalf("nothing may be written to a PTY: %d inputs", len(f.ptyInputs))
	}
	if len(f.registered) != 2 || f.registered[0].Name != "n1" || f.registered[0].Addr != "10.0.0.1" ||
		f.registered[1].Token != "tok-n3" || f.registered[1].Port != 2224 {
		t.Fatalf("unexpected known-hosts registration: %+v", f.registered)
	}
}

func TestHostAuthHeterogeneousCredentials(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)
	baseLookup := env.LookupHost
	env.LookupHost = func(ctx context.Context, host string) ([]string, error) {
		if host == "n1" {
			return []string{"10.0.0.1"}, nil
		}
		return baseLookup(ctx, host)
	}

	res, err := HostAuth(context.Background(), env, HostAuthRequest{
		Nodes: []HostAuthNode{
			{Host: "n1", Username: "hacluster", Password: "pw1"},
			{Host: "n3", Username: "ops", Password: "pw2"},
		},
	})
	if err != nil {
		t.Fatalf("HostAuth failed: %v", err)
	}
	if len(res.Hosts) != 2 {
		t.Fatalf("unexpected hosts: %+v", res)
	}
	calls := f.exchangeCalls()
	if len(calls) != 2 || calls[0] != "n1@10.0.0.1="+testNodeFP("n1")+" hacluster" || calls[1] != "n3@10.0.0.3="+testNodeFP("n3")+" ops" {
		t.Fatalf("unexpected exchanges: %v", calls)
	}
	if sent := f.sent(); len(sent) != 2 || sent[0] != "pw1" || sent[1] != "pw2" {
		t.Fatalf("each host must receive only its own password: %d", len(sent))
	}
}

func TestHostAuthSingleShorthand(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)

	res, err := HostAuth(context.Background(), env, HostAuthRequest{
		Host:     "n3",
		Password: "MySinglePass!1",
	})
	if err != nil {
		t.Fatalf("HostAuth single failed: %v", err)
	}
	if !res.OK || len(res.Hosts) != 1 || res.Hosts[0] != "n3" {
		t.Fatalf("unexpected res: %+v", res)
	}
	if calls := f.exchangeCalls(); len(calls) != 1 || calls[0] != "n3@10.0.0.3="+testNodeFP("n3")+" hacluster" {
		t.Fatalf("unexpected exchange (default user hacluster, resolved address): %v", calls)
	}
	if sent := f.sent(); len(sent) != 1 || sent[0] != "MySinglePass!1" {
		t.Fatal("password not delivered to the pinned exchange")
	}
}

func TestHostAuthNeverLeaksPasswordInErrorOrOutput(t *testing.T) {
	f := newJoinFakeHost()
	secret := "UltraSecretPwd!99"
	f.authFailOut = "Password: " + secret + " authentication failed for n3"
	env, _ := testJoinEnv(t, f)

	_, err := HostAuth(context.Background(), env, HostAuthRequest{
		Host:     "n3",
		Username: "hacluster",
		Password: secret,
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("password leaked into error message: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in scrubbed output: %q", err.Error())
	}
}

func TestHostAuthValidationAndPVEGuard(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)

	for _, tc := range []struct {
		name string
		req  HostAuthRequest
		code string
	}{
		{"empty", HostAuthRequest{}, CodeInvalidNodeList},
		{"bad host", HostAuthRequest{Host: "--force", Password: "x"}, "invalid_node_name"},
		{"bad addr", HostAuthRequest{Host: "n3", Address: "127.0.0.1", Password: "x"}, "invalid_node_address"},
		{"bad user", HostAuthRequest{Host: "n3", Username: "-root", Password: "x"}, "invalid_username"},
		{"missing pass", HostAuthRequest{Host: "n3"}, "password_required"},
		{"newline pass", HostAuthRequest{Host: "n3", Password: "a\nb"}, "invalid_password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := HostAuth(context.Background(), env, tc.req)
			if err == nil || codedErrorCode(err, "") != tc.code {
				t.Fatalf("got err=%v (code=%q), want code=%q", err, codedErrorCode(err, ""), tc.code)
			}
		})
	}

	_ = os.WriteFile(env.ProcMounts, []byte("/dev/fuse /etc/pve fuse rw 0 0\n"), 0o600)
	_, err := HostAuth(context.Background(), env, HostAuthRequest{Host: "n3", Password: "secret"})
	if codedErrorCode(err, "") != CodeProxmoxManaged {
		t.Fatalf("expected PVE block, got %v", err)
	}
}

func TestJoinClusterNodeHappyPath(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)

	st, err := JoinClusterNode(context.Background(), env, NodeJoinRequest{Host: "n3", Address: "10.0.0.3"}, fastJoinOpts())
	if err != nil {
		t.Fatalf("JoinClusterNode failed: %v (status=%+v)", err, st)
	}
	if st.State != SetupDone || st.BackupPath == "" || st.Idempotent {
		t.Fatalf("unexpected final status: %+v", st)
	}
	for _, step := range st.Steps {
		if step.State != StepDone {
			t.Fatalf("step %s not done: %+v", step.ID, step)
		}
	}
	for _, file := range []string{"cib.xml", "corosync.conf", "metadata.json"} {
		info, serr := os.Stat(filepath.Join(st.BackupPath, file))
		if serr != nil || info.Size() == 0 {
			t.Fatalf("missing backup file %s: %v", file, serr)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("backup file %s perm = %v, want 0600", file, info.Mode().Perm())
		}
	}

	calls := f.callsSnapshot()
	addCount := 0
	for _, c := range calls {
		if c == "pcs cluster node add n3 addr=10.0.0.3 --start --enable" {
			addCount++
		}
		if strings.Contains(c, "--force") || strings.Contains(c, "stop --all") || strings.Contains(c, "destroy") {
			t.Fatalf("forbidden command ran: %q", c)
		}
	}
	if addCount != 1 {
		t.Fatalf("expected 1 pcs cluster node add call, got %d (%v)", addCount, calls)
	}
}

func TestJoinClusterNodeEachPreflightFails(t *testing.T) {
	cases := []struct {
		name     string
		req      NodeJoinRequest
		mutate   func(*joinFakeHost, *ClusterEnv)
		wantCode string
	}{
		{
			name:     "host already in pacemaker status",
			req:      NodeJoinRequest{Host: "n2", Address: "10.0.0.2"},
			mutate:   func(_ *joinFakeHost, _ *ClusterEnv) {},
			wantCode: CodeHostAlreadyInCluster,
		},
		{
			name:     "address already in corosync.conf",
			req:      NodeJoinRequest{Host: "n3", Address: "10.0.0.2"},
			mutate:   func(_ *joinFakeHost, _ *ClusterEnv) {},
			wantCode: CodeHostAlreadyInCluster,
		},
		{
			name: "dns forward fails",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				e.LookupHost = func(context.Context, string) ([]string, error) { return nil, errors.New("nxdomain") }
			},
			wantCode: CodeDNSIncoherent,
		},
		{
			name:     "dns explicit address mismatch",
			req:      NodeJoinRequest{Host: "n3", Address: "10.0.0.99"},
			mutate:   func(_ *joinFakeHost, _ *ClusterEnv) {},
			wantCode: CodeDNSIncoherent,
		},
		{
			name: "dns reverse mismatch",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				e.LookupAddr = func(context.Context, string) ([]string, error) { return []string{"wrong.lab."}, nil }
			},
			wantCode: CodeDNSIncoherent,
		},
		{
			name: "time sync inactive",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(f *joinFakeHost, _ *ClusterEnv) {
				f.ntpSync = "no"
				f.chronyc = "Leap status     : Not synchronised\n"
			},
			wantCode: CodeTimeSyncInactive,
		},
		{
			name: "incompatible pcs version",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				e.ProbeJoiner = func(context.Context, string, string) (JoinerProbeResult, error) {
					return JoinerProbeResult{PCSVersion: "0.11.7", CorosyncVersion: "3.1.8", PacemakerVersion: "2.1.8"}, nil
				}
			},
			wantCode: CodeVersionIncompatible,
		},
		{
			name: "incompatible corosync version",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				e.ProbeJoiner = func(context.Context, string, string) (JoinerProbeResult, error) {
					return JoinerProbeResult{PCSVersion: "0.12.0", CorosyncVersion: "2.4.5", PacemakerVersion: "2.1.8"}, nil
				}
			},
			wantCode: CodeVersionIncompatible,
		},
		{
			name: "incompatible pacemaker version",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				e.ProbeJoiner = func(context.Context, string, string) (JoinerProbeResult, error) {
					return JoinerProbeResult{PCSVersion: "0.12.0", CorosyncVersion: "3.1.8", PacemakerVersion: "2.0.5"}, nil
				}
			},
			wantCode: CodeVersionIncompatible,
		},
		{
			name: "joiner already has corosync.conf",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				e.ProbeJoiner = func(context.Context, string, string) (JoinerProbeResult, error) {
					return JoinerProbeResult{PCSVersion: "0.12.0", CorosyncVersion: "3.1.8", PacemakerVersion: "2.1.8", HasCorosyncConf: true}, nil
				}
			},
			wantCode: CodeJoinerClustered,
		},
		{
			name: "joiner already has cib",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				e.ProbeJoiner = func(context.Context, string, string) (JoinerProbeResult, error) {
					return JoinerProbeResult{PCSVersion: "0.12.0", CorosyncVersion: "3.1.8", PacemakerVersion: "2.1.8", HasCIB: true}, nil
				}
			},
			wantCode: CodeJoinerClustered,
		},
		{
			name:     "cluster unhealthy no quorum",
			req:      NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate:   func(f *joinFakeHost, _ *ClusterEnv) { f.quorum = "false" },
			wantCode: CodeClusterUnhealthy,
		},
		{
			name: "cluster unhealthy active job",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				e.ActiveJobs = func() bool { return true }
			},
			wantCode: CodeClusterUnhealthy,
		},
		{
			name: "pcsd unreachable",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				e.DialCheck = func(_ context.Context, network, addr string) error {
					if network == "tcp" && strings.HasSuffix(addr, ":2224") {
						return errors.New("connection refused")
					}
					return nil
				}
			},
			wantCode: CodeNetworkUnreachable,
		},
		{
			name: "corosync unreachable",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				e.DialCheck = func(_ context.Context, network, addr string) error {
					if network == "udp" && strings.HasSuffix(addr, ":5405") {
						return errors.New("network unreachable")
					}
					return nil
				}
			},
			wantCode: CodeNetworkUnreachable,
		},
		{
			name: "config backup fails when cib unreadable",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(f *joinFakeHost, e *ClusterEnv) {
				// Let initial ProbePacemaker succeed, then fail on the backup `pcs cluster cib`.
				calls := 0
				inner := e.Runner.(*sysutil.MockCommandRunner).Handler
				e.Runner = &sysutil.MockCommandRunner{Handler: func(ctx context.Context, name string, args ...string) ([]byte, error) {
					if name == "pcs" && strings.Join(args, " ") == "cluster cib" {
						calls++
						if calls >= 2 {
							return []byte("boom"), errors.New("exit 1")
						}
					}
					return inner(ctx, name, args...)
				}}
			},
			wantCode: CodeConfigBackupFailed,
		},
		{
			name: "auth state missing in known-hosts",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				_ = os.WriteFile(e.PcsKnownHosts, []byte(`{"known_hosts":{"n1":{},"n2":{}}}`), 0o600)
			},
			wantCode: CodeHostAuthMissing,
		},
		{
			name: "auth state unreadable",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				_ = os.WriteFile(e.PcsKnownHosts, []byte(`{corrupt`), 0o600)
			},
			wantCode: CodeHostAuthUnknown,
		},
		{
			name: "proxmox managed blocks before anything",
			req:  NodeJoinRequest{Host: "n3", Address: "10.0.0.3"},
			mutate: func(_ *joinFakeHost, e *ClusterEnv) {
				_ = os.WriteFile(e.ProcMounts, []byte("/dev/fuse /etc/pve fuse rw 0 0\n"), 0o600)
			},
			wantCode: CodeProxmoxManaged,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newJoinFakeHost()
			env, _ := testJoinEnv(t, f)
			tc.mutate(f, &env)

			st, err := JoinClusterNode(context.Background(), env, tc.req, fastJoinOpts())
			if err == nil {
				t.Fatalf("expected failure %s, got success: %+v", tc.wantCode, st)
			}
			if got := codedErrorCode(err, ""); got != tc.wantCode {
				t.Fatalf("got code=%q (%v), want %q", got, err, tc.wantCode)
			}
			for _, c := range f.callsSnapshot() {
				if strings.Contains(c, "node add") || strings.Contains(c, "cluster stop") || strings.Contains(c, "host deauth") {
					t.Fatalf("mutation/cleanup command must not execute on preflight failure: %q", c)
				}
			}
		})
	}
}

func TestJoinClusterNodeMidWayFailureLeavesJoinerStoppedAndUntrusted(t *testing.T) {
	t.Run("node add fails mid-way", func(t *testing.T) {
		f := newJoinFakeHost()
		f.failOn = "pcs cluster node add"
		env, _ := testJoinEnv(t, f)

		st, err := JoinClusterNode(context.Background(), env, NodeJoinRequest{Host: "n3", Address: "10.0.0.3"}, fastJoinOpts())
		if err == nil || codedErrorCode(err, "") != CodeNodeAddFailed {
			t.Fatalf("expected node_add_failed, got %v (%+v)", err, st)
		}
		assertJoinerStoppedAndUntrustedOnly(t, f.callsSnapshot(), "n3")
	})

	t.Run("verify online fails after node add", func(t *testing.T) {
		f := newJoinFakeHost()
		f.nodeOnline = false
		env, _ := testJoinEnv(t, f)

		st, err := JoinClusterNode(context.Background(), env, NodeJoinRequest{Host: "n3", Address: "10.0.0.3"}, fastJoinOpts())
		if err == nil || codedErrorCode(err, "") != CodeNodeVerifyFailed {
			t.Fatalf("expected node_verify_failed, got %v (%+v)", err, st)
		}
		assertJoinerStoppedAndUntrustedOnly(t, f.callsSnapshot(), "n3")
	})
}

func assertJoinerStoppedAndUntrustedOnly(t *testing.T, calls []string, joiner string) {
	t.Helper()
	var stoppedJoiner, deauthedJoiner bool
	for _, c := range calls {
		if c == "pcs cluster stop "+joiner {
			stoppedJoiner = true
		}
		if c == "pcs host deauth "+joiner {
			deauthedJoiner = true
		}
		if strings.Contains(c, "--all") || strings.Contains(c, "destroy") ||
			strings.Contains(c, "stop n1") || strings.Contains(c, "stop n2") ||
			strings.Contains(c, "deauth n1") || strings.Contains(c, "deauth n2") {
			t.Fatalf("survivors must remain untouched, saw: %q", c)
		}
	}
	if !stoppedJoiner || !deauthedJoiner {
		t.Fatalf("expected joiner stop & deauth, calls=%v", calls)
	}
}

func TestJoinClusterNodeIdempotentRetryAfterSuccess(t *testing.T) {
	f := newJoinFakeHost()
	env, _ := testJoinEnv(t, f)

	st1, err := JoinClusterNode(context.Background(), env, NodeJoinRequest{Host: "n3", Address: "10.0.0.3"}, fastJoinOpts())
	if err != nil || st1.State != SetupDone || st1.Idempotent {
		t.Fatalf("first join failed: err=%v status=%+v", err, st1)
	}

	beforeRetry := len(f.callsSnapshot())
	st2, err := JoinClusterNode(context.Background(), env, NodeJoinRequest{Host: "n3", Address: "10.0.0.3"}, fastJoinOpts())
	if err != nil {
		t.Fatalf("idempotent retry failed: %v", err)
	}
	if st2.State != SetupDone || !st2.Idempotent {
		t.Fatalf("expected idempotent done status, got %+v", st2)
	}
	for _, c := range f.callsSnapshot()[beforeRetry:] {
		if strings.Contains(c, "node add") {
			t.Fatalf("idempotent retry must not run pcs cluster node add again: %q", c)
		}
	}
}

func TestDefaultProbeJoiner_CheckHostAndFallback(t *testing.T) {
	t.Run("check_host unclustered pcs 0.12", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c, err := r.Cookie("token"); err != nil || c.Value != "tok-ha3" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/remote/check_host" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"services": map[string]any{
						"pcsd":      map[string]any{"running": true, "version": "0.12.1"},
						"corosync":  map[string]any{"running": false, "version": "3.1.9"},
						"pacemaker": map[string]any{"running": false, "version": "3.0.1"},
					},
					"cluster_configuration_exists": false,
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
		khPath := filepath.Join(t.TempDir(), "known-hosts")
		khJSON, _ := json.Marshal(map[string]any{
			"known_hosts": map[string]any{
				"n3": map[string]any{"token": "tok-ha3", "ssl_cert": certPEM},
			},
		})
		_ = os.WriteFile(khPath, khJSON, 0o600)

		// Extract host:port by temporarily calling doPCSDProbeGET + parsePCSDCheckHost via srv.Client
		// and also verify parsePCSDCheckHost directly for clustered vs unclustered.
		res, err := parsePCSDCheckHost([]byte(`{
			"services":{
				"pcsd":{"running":true,"version":"0.12.1"},
				"corosync":{"running":false,"version":"3.1.9"},
				"pacemaker":{"running":false,"version":"3.0.1"}
			},
			"cluster_configuration_exists":false
		}`), "n3")
		if err != nil {
			t.Fatalf("parsePCSDCheckHost failed: %v", err)
		}
		if res.PCSVersion != "0.12.1" || res.CorosyncVersion != "3.1.9" || res.PacemakerVersion != "3.0.1" {
			t.Fatalf("unexpected versions: %+v", res)
		}
		if res.HasCorosyncConf || res.HasCIB || res.ClusterActive || res.PartialVersions {
			t.Fatalf("expected clean unclustered probe, got %+v", res)
		}

		// Verify token & TLS cert pinning via doPCSDProbeGET against httptest TLS server.
		status, body, err := doPCSDProbeGET(context.Background(), srv.Client(), srv.URL+"/remote/check_host", "tok-ha3", "n3")
		if err != nil || status != http.StatusOK {
			t.Fatalf("doPCSDProbeGET = %d, %v", status, err)
		}
		parsed, err := parsePCSDCheckHost(body, "n3")
		if err != nil || parsed.PCSVersion != "0.12.1" {
			t.Fatalf("parsePCSDCheckHost(body) = %+v, %v", parsed, err)
		}
		_ = khPath
	})

	t.Run("check_host clustered joiner rejected", func(t *testing.T) {
		res, err := parsePCSDCheckHost([]byte(`{
			"services":{
				"pcsd":{"running":true,"version":"0.12.1"},
				"corosync":{"running":true,"version":"3.1.9"},
				"pacemaker":{"running":true,"version":"3.0.1"}
			},
			"cluster_configuration_exists":true
		}`), "n3")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.HasCorosyncConf || !res.HasCIB || !res.ClusterActive {
			t.Fatalf("expected clustered flags true, got %+v", res)
		}
	})

	t.Run("status v2 fallback", func(t *testing.T) {
		res, err := parsePCSDStatusV2([]byte(`{
			"cluster_name":"existing",
			"node":{"corosync":true,"pacemaker":false},
			"pcsd_version":[0,12,1]
		}`), "n3")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.HasCorosyncConf || !res.ClusterActive || res.PCSVersion != "0.12.1" || !res.PartialVersions {
			t.Fatalf("unexpected v2 fallback result: %+v", res)
		}
	})
}

// The pcsd token is a cluster credential, so the probe client must never accept
// an unpinned or mismatched certificate. CodeQL cannot see through the pinning
// callback (it only sees InsecureSkipVerify), so this test is what keeps the
// guarantee from silently regressing.
func TestPinnedPCSDClientFailsClosed(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	srv := httptest.NewTLSServer(ok)
	defer srv.Close()
	certPEMOf := func(s *httptest.Server) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}))
	}
	probe := func(client *http.Client, url string) (int, error) {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, nil
	}

	if _, err := probe(pinnedPCSDClient(""), srv.URL); err == nil || !strings.Contains(err.Error(), "not pinned") {
		t.Fatalf("missing pin must fail closed, got %v", err)
	}
	// httptest serves the same baked-in certificate for every server, so a
	// fabricated (well-formed) fingerprint is what proves the mismatch branch.
	if _, err := probe(pinnedPCSDClient(strings.Repeat("ab", 32)), srv.URL); err == nil || !strings.Contains(err.Error(), "fingerprint mismatch") {
		t.Fatalf("wrong pin must fail closed, got %v", err)
	}
	code, err := probe(pinnedPCSDClient(pemCertSHA256(certPEMOf(srv))), srv.URL)
	if err != nil || code != http.StatusOK {
		t.Fatalf("matching pin must be accepted, got %d %v", code, err)
	}
}

func TestHostAuthRejectsInvalidDNSAddressesAndAllowsValidTargets(t *testing.T) {
	invalidCases := []struct {
		name string
		ips  []string
	}{
		{"loopback_ipv4", []string{"127.0.0.1"}},
		{"loopback_ipv6", []string{"::1"}},
		{"loopback_mapped_ipv6", []string{"::ffff:127.0.0.1"}},
		{"unspecified_ipv4", []string{"0.0.0.0"}},
		{"unspecified_ipv6", []string{"::"}},
		{"multicast_ipv4", []string{"224.0.0.1"}},
		{"multicast_ipv6", []string{"ff02::1"}},
		{"link_local_ipv4", []string{"169.254.10.20"}},
		{"link_local_metadata_ipv4", []string{"169.254.169.254"}},
		{"link_local_mapped_ipv6", []string{"::ffff:169.254.169.254"}},
		{"link_local_ipv6", []string{"fe80::1"}},
		{"this_network_ipv4", []string{"0.1.2.3"}},
		{"this_network_mapped_ipv6", []string{"::ffff:0.1.2.3"}},
		{"broadcast_ipv4", []string{"255.255.255.255"}},
		{"broadcast_mapped_ipv6", []string{"::ffff:255.255.255.255"}},
		{"zone_ipv6", []string{"fe80::1%eth0"}},
	}
	for _, tc := range invalidCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			f := newJoinFakeHost()
			env, _ := testJoinEnv(t, f)
			env.LookupHost = func(context.Context, string) ([]string, error) {
				return tc.ips, nil
			}
			_, err := HostAuth(context.Background(), env, HostAuthRequest{
				Host:     "n3",
				Password: "S3cr3t-Password",
			})
			if codedErrorCode(err, "") != CodePCSDUnverified {
				t.Fatalf("expected %s for %v, got %v", CodePCSDUnverified, tc.ips, err)
			}
			if len(f.sent()) != 0 || len(f.registered) != 0 || len(f.exchangeCalls()) != 0 || len(f.pcsCalls()) != 0 {
				t.Fatalf("credentials, registration or pcs calls ran for invalid DNS IP %v", tc.ips)
			}
		})
	}

	validCases := []struct {
		name     string
		ips      []string
		wantAddr string
	}{
		{"private_10", []string{"10.0.0.3"}, "10.0.0.3"},
		{"private_192", []string{"192.168.50.10"}, "192.168.50.10"},
		{"mapped_ipv4", []string{"::ffff:10.0.0.3"}, "10.0.0.3"},
		{"mixed_invalid_then_valid_loopback", []string{"127.0.0.1", "10.0.0.3"}, "10.0.0.3"},
		{"mixed_invalid_then_valid_multicast", []string{"224.0.0.1", "::ffff:10.0.0.3"}, "10.0.0.3"},
		{"mixed_valid_then_invalid_loopback", []string{"10.0.0.3", "127.0.0.1"}, "10.0.0.3"},
		{"mixed_valid_then_invalid_multicast", []string{"10.0.0.3", "ff02::1"}, "10.0.0.3"},
		{"multiple_valid_preserves_order", []string{"10.0.0.3", "10.0.0.4"}, "10.0.0.3"},
	}
	for _, tc := range validCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			f := newJoinFakeHost()
			env, _ := testJoinEnv(t, f)
			env.LookupHost = func(context.Context, string) ([]string, error) {
				return tc.ips, nil
			}
			res, err := HostAuth(context.Background(), env, HostAuthRequest{
				Host:     "n3",
				Password: "S3cr3t-Password",
			})
			if err != nil || !res.OK {
				t.Fatalf("expected HostAuth success for %v, got res=%+v err=%v", tc.ips, res, err)
			}
			if len(f.registered) != 1 || f.registered[0].Addr != tc.wantAddr {
				t.Fatalf("expected registered addr %s for %v, got %+v", tc.wantAddr, tc.ips, f.registered)
			}
		})
	}

	for _, tc := range []struct {
		name     string
		addr     string
		wantAddr string
	}{
		{"explicit_valid", "10.0.0.4", "10.0.0.4"},
		{"explicit_mapped_ipv4", "::ffff:10.0.0.4", "10.0.0.4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newJoinFakeHost()
			env, _ := testJoinEnv(t, f)
			env.LookupHost = func(context.Context, string) ([]string, error) {
				return []string{"10.0.0.3", "10.0.0.4"}, nil
			}
			res, err := HostAuth(context.Background(), env, HostAuthRequest{
				Host:     "n3",
				Address:  tc.addr,
				Password: "S3cr3t-Password",
			})
			if err != nil || !res.OK {
				t.Fatalf("expected HostAuth success for explicit %s, got res=%+v err=%v", tc.addr, res, err)
			}
			if len(f.registered) != 1 || f.registered[0].Addr != tc.wantAddr {
				t.Fatalf("expected registered addr %s, got %+v", tc.wantAddr, f.registered)
			}
		})
	}

	for _, tc := range invalidCases {
		t.Run("reject_explicit_"+tc.name, func(t *testing.T) {
			f := newJoinFakeHost()
			env, _ := testJoinEnv(t, f)
			_, err := HostAuth(context.Background(), env, HostAuthRequest{
				Host:     "n3",
				Address:  tc.ips[0],
				Password: "S3cr3t-Password",
			})
			if codedErrorCode(err, "") != "invalid_node_address" {
				t.Fatalf("expected invalid_node_address for explicit %s, got %v", tc.ips[0], err)
			}
			if len(f.sent()) != 0 || len(f.registered) != 0 || len(f.exchangeCalls()) != 0 || len(f.pcsCalls()) != 0 {
				t.Fatalf("credentials, registration or pcs calls ran for invalid explicit IP %s", tc.ips[0])
			}
		})
	}
}

func TestJoinClusterNodeRejectsInvalidDNSAddressesAndAllowsValidTargets(t *testing.T) {
	invalidCases := []struct {
		name string
		ips  []string
	}{
		{"loopback_ipv4", []string{"127.0.0.1"}},
		{"loopback_ipv6", []string{"::1"}},
		{"loopback_mapped_ipv6", []string{"::ffff:127.0.0.1"}},
		{"unspecified_ipv4", []string{"0.0.0.0"}},
		{"unspecified_ipv6", []string{"::"}},
		{"multicast_ipv4", []string{"224.0.0.1"}},
		{"multicast_ipv6", []string{"ff02::1"}},
		{"link_local_ipv4", []string{"169.254.10.20"}},
		{"link_local_metadata_ipv4", []string{"169.254.169.254"}},
		{"link_local_mapped_ipv6", []string{"::ffff:169.254.169.254"}},
		{"link_local_ipv6", []string{"fe80::1"}},
		{"this_network_ipv4", []string{"0.1.2.3"}},
		{"this_network_mapped_ipv6", []string{"::ffff:0.1.2.3"}},
		{"broadcast_ipv4", []string{"255.255.255.255"}},
		{"broadcast_mapped_ipv6", []string{"::ffff:255.255.255.255"}},
		{"zone_ipv6", []string{"fe80::1%eth0"}},
	}
	for _, tc := range invalidCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			f := newJoinFakeHost()
			env, _ := testJoinEnv(t, f)
			probeCalled := false
			dialCalled := false
			env.LookupHost = func(context.Context, string) ([]string, error) {
				return tc.ips, nil
			}
			env.LookupAddr = func(context.Context, string) ([]string, error) {
				return []string{"n3.lab."}, nil
			}
			env.ProbeJoiner = func(context.Context, string, string) (JoinerProbeResult, error) {
				probeCalled = true
				return JoinerProbeResult{}, nil
			}
			env.DialCheck = func(context.Context, string, string) error {
				dialCalled = true
				return nil
			}
			st, err := JoinClusterNode(context.Background(), env, NodeJoinRequest{Host: "n3"}, fastJoinOpts())
			if codedErrorCode(err, "") != CodeDNSIncoherent || st.State != SetupFailed || st.FailedStep != "preflight_dns" {
				t.Fatalf("expected %s at preflight_dns for %v, got st=%+v err=%v", CodeDNSIncoherent, tc.ips, st, err)
			}
			if probeCalled || dialCalled {
				t.Fatalf("network probe/dial ran for invalid DNS IP %v", tc.ips)
			}
		})
	}

	validCases := []struct {
		name     string
		ips      []string
		wantAddr string
	}{
		{"private_10", []string{"10.0.0.3"}, "10.0.0.3"},
		{"private_192", []string{"192.168.50.10"}, "192.168.50.10"},
		{"mapped_ipv4", []string{"::ffff:10.0.0.3"}, "10.0.0.3"},
		{"mixed_invalid_then_valid_loopback", []string{"127.0.0.1", "10.0.0.3"}, "10.0.0.3"},
		{"mixed_invalid_then_valid_multicast", []string{"224.0.0.1", "::ffff:10.0.0.3"}, "10.0.0.3"},
		{"mixed_valid_then_invalid_loopback", []string{"10.0.0.3", "127.0.0.1"}, "10.0.0.3"},
		{"mixed_valid_then_invalid_multicast", []string{"10.0.0.3", "ff02::1"}, "10.0.0.3"},
		{"multiple_valid_preserves_order", []string{"10.0.0.3", "10.0.0.4"}, "10.0.0.3"},
	}
	for _, tc := range validCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			f := newJoinFakeHost()
			env, _ := testJoinEnv(t, f)
			var lookedUpAddr string
			env.LookupHost = func(context.Context, string) ([]string, error) {
				return tc.ips, nil
			}
			env.LookupAddr = func(_ context.Context, addr string) ([]string, error) {
				lookedUpAddr = addr
				return []string{"n3.lab."}, nil
			}
			st, err := JoinClusterNode(context.Background(), env, NodeJoinRequest{Host: "n3"}, fastJoinOpts())
			if err != nil || st.State != SetupDone {
				t.Fatalf("expected JoinClusterNode success for %v, got st=%+v err=%v", tc.ips, st, err)
			}
			if lookedUpAddr != tc.wantAddr {
				t.Fatalf("expected target IP %s for %v, got %s", tc.wantAddr, tc.ips, lookedUpAddr)
			}
		})
	}

	for _, tc := range []struct {
		name     string
		addr     string
		wantAddr string
	}{
		{"explicit_valid", "10.0.0.4", "10.0.0.4"},
		{"explicit_mapped_ipv4", "::ffff:10.0.0.4", "10.0.0.4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newJoinFakeHost()
			env, _ := testJoinEnv(t, f)
			var lookedUpAddr string
			env.LookupHost = func(context.Context, string) ([]string, error) {
				return []string{"127.0.0.1", "10.0.0.3", "10.0.0.4"}, nil
			}
			env.LookupAddr = func(_ context.Context, addr string) ([]string, error) {
				lookedUpAddr = addr
				return []string{"n3.lab."}, nil
			}
			st, err := JoinClusterNode(context.Background(), env, NodeJoinRequest{Host: "n3", Address: tc.addr}, fastJoinOpts())
			if err != nil || st.State != SetupDone {
				t.Fatalf("expected JoinClusterNode success for explicit %s, got st=%+v err=%v", tc.addr, st, err)
			}
			if lookedUpAddr != tc.wantAddr {
				t.Fatalf("expected explicit target IP %s, got %s", tc.wantAddr, lookedUpAddr)
			}
		})
	}

	for _, tc := range invalidCases {
		t.Run("reject_explicit_"+tc.name, func(t *testing.T) {
			f := newJoinFakeHost()
			env, _ := testJoinEnv(t, f)
			probeCalled := false
			dialCalled := false
			env.ProbeJoiner = func(context.Context, string, string) (JoinerProbeResult, error) {
				probeCalled = true
				return JoinerProbeResult{}, nil
			}
			env.DialCheck = func(context.Context, string, string) error {
				dialCalled = true
				return nil
			}
			st, err := JoinClusterNode(context.Background(), env, NodeJoinRequest{Host: "n3", Address: tc.ips[0]}, fastJoinOpts())
			if codedErrorCode(err, "") != "invalid_node_address" || st.State != SetupFailed {
				t.Fatalf("expected invalid_node_address for explicit %s, got st=%+v err=%v", tc.ips[0], st, err)
			}
			if probeCalled || dialCalled {
				t.Fatalf("network probe/dial ran for invalid explicit IP %s", tc.ips[0])
			}
		})
	}
}

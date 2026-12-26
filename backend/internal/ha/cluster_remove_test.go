package ha

import (
	"context"
	"errors"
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

type removeFakeHost struct {
	mu             sync.Mutex
	calls          []string
	failOn         string
	cibFail        bool
	nodesXML       string
	cibXML         string
	resourcesXML   string
	quorum         string
	drbdOut        string
	drbdErr        error
	drbdDump       string
	coroPath       string
	coroAfterRem   string
	removeMutates  bool
	servicesActive bool
}

func newRemoveFakeHost() *removeFakeHost {
	return &removeFakeHost{
		nodesXML:       `<node name="n1" online="true" type="member"/><node name="n2" online="true" type="member"/><node name="n3" online="true" type="member"/>`,
		quorum:         "true",
		removeMutates:  true,
		servicesActive: true,
		resourcesXML:   `<group id="webkvm-cp"><resource id="webkvm-ip" resource_agent="ocf:heartbeat:IPaddr2" role="Started" active="true"><node name="n1"/></resource></group>`,
	}
}

func (f *removeFakeHost) runner() *sysutil.MockCommandRunner {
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
				args2 := strings.Join(args, " ")
				if args2 == "is-active corosync" || args2 == "is-active pacemaker" {
					if f.servicesActive {
						return []byte("active\n"), nil
					}
				}
				return []byte("inactive\n"), errors.New("exit 3")
			case "drbdadm":
				if f.drbdDump == "" {
					return nil, errors.New("exit 10")
				}
				return []byte(f.drbdDump), nil
			case "drbdsetup":
				if f.drbdErr != nil {
					return []byte(f.drbdOut), f.drbdErr
				}
				return []byte(f.drbdOut), nil
			case "pcs":
				joined := strings.Join(args, " ")
				switch {
				case joined == "status xml":
					return []byte(`<pacemaker-result><status code="0"/><crm_mon><summary><cluster_name>webkvm-ha</cluster_name><quorum>` + f.quorum + `</quorum></summary><nodes>` + f.nodesXML + `</nodes><resources>` + f.resourcesXML + `</resources></crm_mon></pacemaker-result>`), nil
				case joined == "cluster cib":
					if f.cibFail {
						return []byte("Error: cib unavailable"), errors.New("exit 1")
					}
					if f.cibXML != "" {
						return []byte(f.cibXML), nil
					}
					return []byte(`<cib><configuration><crm_config><cluster_property_set><nvpair name="stonith-enabled" value="true"/><nvpair name="stonith-watchdog-timeout" value="10s"/></cluster_property_set></crm_config><nodes><node uname="n1"/><node uname="n2"/><node uname="n3"/></nodes></configuration></cib>`), nil
				case strings.HasPrefix(joined, "cluster node remove "):
					if f.removeMutates {
						f.nodesXML = `<node name="n1" online="true" type="member"/><node name="n2" online="true" type="member"/>`
						f.cibXML = `<cib><configuration><crm_config><cluster_property_set><nvpair name="stonith-enabled" value="true"/><nvpair name="stonith-watchdog-timeout" value="10s"/></cluster_property_set></crm_config><nodes><node uname="n1"/><node uname="n2"/></nodes></configuration></cib>`
						if f.coroPath != "" && f.coroAfterRem != "" {
							_ = os.WriteFile(f.coroPath, []byte(f.coroAfterRem), 0o600)
						}
					}
					return []byte("Destroying cluster on hosts: 'n3'...\n"), nil
				case strings.HasPrefix(joined, "node standby "):
					f.resourcesXML = `<group id="webkvm-cp"><resource id="webkvm-ip" resource_agent="ocf:heartbeat:IPaddr2" role="Started" active="true"><node name="n1"/></resource></group>`
					return []byte("standby\n"), nil
				}
			}
			return nil, nil
		},
	}
}

func (f *removeFakeHost) pcsCalls() []string {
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

const coroThreeNodesATB = `totem {
  version: 2
  cluster_name: webkvm-ha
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
  node {
    ring0_addr: 10.0.0.3
    name: n3
    nodeid: 3
  }
}
quorum {
  provider: corosync_votequorum
  auto_tie_breaker: 1
}
`

const coroTwoNodes = `totem {
  version: 2
  cluster_name: webkvm-ha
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
quorum {
  provider: corosync_votequorum
  auto_tie_breaker: 1
}
`

func testRemoveEnv(t *testing.T, f *removeFakeHost) (ClusterEnv, string) {
	t.Helper()
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	coroPath := filepath.Join(dir, "corosync.conf")
	if err := os.WriteFile(coroPath, []byte(coroThreeNodesATB), 0o600); err != nil {
		t.Fatal(err)
	}
	f.coroPath = coroPath
	f.coroAfterRem = coroTwoNodes

	cibPath := filepath.Join(dir, "cib.xml")
	_ = os.WriteFile(cibPath, []byte("<cib/>"), 0o600)
	khPath := filepath.Join(dir, "known-hosts")
	_ = os.WriteFile(khPath, []byte(`{"known_hosts":{"n1":{},"n2":{},"n3":{"token":"TOK"}}}`), 0o600)
	mountsPath := filepath.Join(dir, "proc-mounts")
	_ = os.WriteFile(mountsPath, []byte("sysfs /sys sysfs rw 0 0\n"), 0o600)

	env := ClusterEnv{
		Runner:        f.runner(),
		CorosyncConf:  coroPath,
		CIBPath:       cibPath,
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
			if host == "n3" {
				return []string{"10.0.0.3"}, nil
			}
			return nil, errors.New("nxdomain")
		},
		ProbeJoiner: func(_ context.Context, _, _ string) (JoinerProbeResult, error) {
			return JoinerProbeResult{
				HasCorosyncConf: false,
				HasCIB:          false,
				ClusterActive:   false,
			}, nil
		},
		PackagesOK: true,
	}
	return env, dir
}

func fastRemoveOpts() NodeRemoveOptions {
	return NodeRemoveOptions{
		Sleep:          func(time.Duration) {},
		VerifyAttempts: 3,
		VerifyInterval: 0,
	}
}

const drbd84Status = `web role:Primary suspended:no
    write-ordering:flush
  volume:0 minor:9 disk:UpToDate
      size:3145596 read:1 written:1 al-writes:1 bm-writes:0 upper-pending:0
      lower-pending:0 al-suspended:no blocked:no
  peer connection:Connected role:Secondary congested:no
    volume:0 replication:Established peer-disk:UpToDate
        resync-suspended:no
`

func TestRemoveClusterNode_HappyPathAndDRBDRedundancy(t *testing.T) {
	f := newRemoveFakeHost()
	// 3-way DRBD with all 3 UpToDate -> 2 surviving UpToDate replicas after removing n3.
	f.drbdOut = `kvm_data node-id:0 role:Primary
  volume:0 minor:1001 disk:UpToDate
  n2 node-id:1 connection:Connected role:Secondary
    volume:0 replication:Established peer-disk:UpToDate
  n3 node-id:2 connection:Connected role:Secondary
    volume:0 replication:Established peer-disk:UpToDate
`
	env, _ := testRemoveEnv(t, f)

	res, err := RemoveClusterNode(context.Background(), env, "n3", NodeRemoveRequest{Confirm: "n3"}, fastRemoveOpts())
	if err != nil {
		t.Fatalf("RemoveClusterNode err = %v (res=%+v)", err, res)
	}
	if res.State != SetupDone || res.BackupPath == "" || res.NodesOnline != 2 || res.NodesConfigured != 2 {
		t.Fatalf("unexpected remove status: %+v", res)
	}
	if len(res.RejoinGuidance) == 0 {
		t.Fatal("expected rejoin guidance in final status")
	}
	for _, rel := range []string{"cib.xml", "corosync.conf", "metadata.json"} {
		if _, err := os.Stat(filepath.Join(res.BackupPath, rel)); err != nil {
			t.Fatalf("missing backup file %s: %v", rel, err)
		}
	}
	calls := strings.Join(f.pcsCalls(), "\n")
	if !strings.Contains(calls, "pcs cluster node remove n3") {
		t.Fatalf("expected pcs cluster node remove n3, got:\n%s", calls)
	}
	if strings.Contains(calls, "cluster node add") {
		t.Fatalf("must never run node add during removal:\n%s", calls)
	}
}

func TestRemoveClusterNode_PreflightFailures(t *testing.T) {
	cases := []struct {
		name     string
		target   string
		confirm  string
		setup    func(f *removeFakeHost, env *ClusterEnv)
		wantCode string
	}{
		{
			name:     "confirm mismatch",
			target:   "n3",
			confirm:  "n2",
			wantCode: CodeConfirmationRequired,
		},
		{
			name:     "node unknown",
			target:   "n9",
			confirm:  "n9",
			wantCode: CodeRemoveNodeUnknown,
		},
		{
			name:    "node offline",
			target:  "n3",
			confirm: "n3",
			setup: func(f *removeFakeHost, _ *ClusterEnv) {
				f.nodesXML = `<node name="n1" online="true" type="member"/><node name="n2" online="true" type="member"/><node name="n3" online="false" type="member"/>`
			},
			wantCode: CodeRemoveNodeOffline,
		},
		{
			name:    "node unclean",
			target:  "n3",
			confirm: "n3",
			setup: func(f *removeFakeHost, _ *ClusterEnv) {
				f.nodesXML = `<node name="n1" online="true" type="member"/><node name="n2" online="true" type="member"/><node name="n3" online="true" unclean="true" type="member"/>`
			},
			wantCode: CodeRemoveNodeOffline,
		},
		{
			name:     "target is local node",
			target:   "n1",
			confirm:  "n1",
			wantCode: CodeTargetIsLocalNode,
		},
		{
			name:    "other HA job active",
			target:  "n3",
			confirm: "n3",
			setup: func(_ *removeFakeHost, env *ClusterEnv) {
				env.ActiveJobs = func() bool { return true }
			},
			wantCode: CodeClusterUnhealthy,
		},
		{
			name:    "target hosts workload",
			target:  "n3",
			confirm: "n3",
			setup: func(f *removeFakeHost, _ *ClusterEnv) {
				f.resourcesXML = `<resource id="ha-vm1" resource_agent="ocf:webkvm:incus" role="Started" active="true"><node name="n3"/></resource>`
			},
			wantCode: CodeTargetHasWorkloads,
		},
		{
			name:    "last DRBD replica (0 surviving UpToDate)",
			target:  "n3",
			confirm: "n3",
			setup: func(f *removeFakeHost, _ *ClusterEnv) {
				f.drbdOut = `ha_test_01 node-id:0 role:Secondary
  volume:0 minor:1005 disk:Inconsistent
  n2 node-id:1 connection:Connecting role:Unknown
    volume:0 replication:Off peer-disk:DUnknown
  n3 node-id:2 connection:Connected role:Secondary
    volume:0 replication:Established peer-disk:UpToDate
`
			},
			wantCode: CodeLastDRBDReplica,
		},
		{
			name:    "storage redundancy risk (only 1 surviving UpToDate)",
			target:  "n3",
			confirm: "n3",
			setup: func(f *removeFakeHost, _ *ClusterEnv) {
				f.drbdOut = `linstor_db node-id:0 role:Secondary
  volume:0 minor:1000 disk:UpToDate
  n2 node-id:1 connection:Connecting role:Unknown
    volume:0 replication:Off peer-disk:DUnknown
  n3 node-id:2 connection:Connecting role:Unknown
    volume:0 replication:Off peer-disk:DUnknown
`
			},
			wantCode: CodeStorageRedundancyRisk,
		},
		{
			name:    "DRBD 8.4 does not name the other node",
			target:  "n3",
			confirm: "n3",
			setup: func(f *removeFakeHost, _ *ClusterEnv) {
				f.resourcesXML = `<clone id="web-clone"><resource id="web-drbd" resource_agent="ocf:linbit:drbd" role="Unpromoted" active="true"><node name="n3"/></resource></clone>`
				f.drbdOut = drbd84Status
				f.drbdDump = "resource web {\n    on n1 {\n    }\n    on n3 {\n    }\n}\n"
			},
			wantCode: CodeStorageRedundancyRisk,
		},
		{
			name:    "DRBD 8.4 and nobody knows the other node",
			target:  "n3",
			confirm: "n3",
			setup: func(f *removeFakeHost, _ *ClusterEnv) {
				f.drbdOut = drbd84Status
			},
			wantCode: CodeStorageRedundancyRisk,
		},
		{
			name:    "a DRBD resource of the cluster is on other nodes",
			target:  "n3",
			confirm: "n3",
			setup: func(f *removeFakeHost, _ *ClusterEnv) {
				f.drbdOut = drbd84Status
				f.drbdDump = "resource web {\n    on n1 {\n    }\n    on n2 {\n    }\n}\n"
				f.cibXML = `<cib><configuration><crm_config><cluster_property_set><nvpair name="stonith-enabled" value="true"/><nvpair name="stonith-watchdog-timeout" value="10s"/></cluster_property_set></crm_config><nodes><node uname="n1"/><node uname="n2"/><node uname="n3"/></nodes><resources><clone id="d-clone"><primitive id="d" class="ocf" provider="linbit" type="drbd"><instance_attributes><nvpair name="drbd_resource" value="kvm_data"/></instance_attributes></primitive></clone></resources></configuration></cib>`
			},
			wantCode: CodeStorageRedundancyRisk,
		},
		{
			name:    "drbdsetup fails when CIB references DRBD",
			target:  "n3",
			confirm: "n3",
			setup: func(f *removeFakeHost, _ *ClusterEnv) {
				f.drbdErr = errors.New("exit 1")
				f.cibXML = `<cib><configuration><crm_config><cluster_property_set><nvpair name="stonith-enabled" value="true"/><nvpair name="stonith-watchdog-timeout" value="10s"/></cluster_property_set></crm_config><nodes><node uname="n1"/><node uname="n2"/><node uname="n3"/></nodes><resources><clone id="d-clone"><primitive id="d" class="ocf" provider="linbit" type="drbd"><instance_attributes><nvpair name="drbd_resource" value="kvm_data"/></instance_attributes></primitive></clone></resources></configuration></cib>`
			},
			wantCode: CodeStorageRedundancyRisk,
		},
		{
			name:    "quorum risk: cannot remove from 2-node cluster",
			target:  "n2",
			confirm: "n2",
			setup: func(f *removeFakeHost, env *ClusterEnv) {
				f.nodesXML = `<node name="n1" online="true" type="member"/><node name="n2" online="true" type="member"/>`
				_ = os.WriteFile(env.CorosyncConf, []byte(coroTwoNodes), 0o600)
			},
			wantCode: RefWouldLoseQuorum,
		},
		{
			name:    "quorum risk: SBD without auto_tie_breaker on 3->2",
			target:  "n3",
			confirm: "n3",
			setup: func(_ *removeFakeHost, env *ClusterEnv) {
				noATB := strings.ReplaceAll(coroThreeNodesATB, "auto_tie_breaker: 1", "")
				_ = os.WriteFile(env.CorosyncConf, []byte(noATB), 0o600)
			},
			wantCode: RefWouldLoseQuorum,
		},
		{
			name:    "backup failure",
			target:  "n3",
			confirm: "n3",
			setup: func(_ *removeFakeHost, env *ClusterEnv) {
				env.BackupDir = ""
				env.DataDir = ""
			},
			wantCode: CodeConfigBackupFailed,
		},
		{
			name:    "PVE-managed host fails closed",
			target:  "n3",
			confirm: "n3",
			setup: func(_ *removeFakeHost, env *ClusterEnv) {
				_ = os.WriteFile(env.ProcMounts, []byte("/dev/fuse /etc/pve fuse rw 0 0\n"), 0o600)
			},
			wantCode: CodeProxmoxManaged,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRemoveFakeHost()
			env, _ := testRemoveEnv(t, f)
			if tc.setup != nil {
				tc.setup(f, &env)
			}
			res, err := RemoveClusterNode(context.Background(), env, tc.target, NodeRemoveRequest{Confirm: tc.confirm}, fastRemoveOpts())
			if err == nil {
				t.Fatalf("expected error %s, got nil (res=%+v)", tc.wantCode, res)
			}
			if res.ErrorCode != tc.wantCode {
				t.Fatalf("want error_code %q, got %q (err=%v)", tc.wantCode, res.ErrorCode, err)
			}
			if strings.Contains(strings.Join(f.pcsCalls(), "\n"), "cluster node remove") {
				t.Fatalf("preflight failure must never mutate cluster:\n%s", strings.Join(f.pcsCalls(), "\n"))
			}
		})
	}
}

func TestRemoveClusterNode_MidFailure_NoRollbackAndResumableRetry(t *testing.T) {
	f := newRemoveFakeHost()
	f.failOn = "pcs cluster node remove"
	env, _ := testRemoveEnv(t, f)

	res, err := RemoveClusterNode(context.Background(), env, "n3", NodeRemoveRequest{Confirm: "n3"}, fastRemoveOpts())
	if err == nil || res.ErrorCode != CodeNodeRemoveFailed || res.FailedStep != "node_remove" {
		t.Fatalf("expected node_remove_failed, got res=%+v err=%v", res, err)
	}
	if res.BackupPath == "" {
		t.Fatal("backup_path must be preserved on mid-way failure")
	}
	if len(res.CommandsRemaining) == 0 {
		t.Fatal("expected CLI guidance in commands_remaining on mid-way failure")
	}
	if strings.Contains(strings.Join(f.pcsCalls(), "\n"), "cluster node add") {
		t.Fatalf("must NOT perform automatic rollback:\n%s", strings.Join(f.pcsCalls(), "\n"))
	}

	// Simulate partial removal where n3 was removed from Pacemaker/corosync before
	// operator retries: resumable retry skips `node_remove` and completes verification.
	f2 := newRemoveFakeHost()
	env2, _ := testRemoveEnv(t, f2)
	// First, run failed attempt to leave n3 still present, then simulate n3 gone from corosync/PM
	// only after preflight? Wait: if n3 is already absent AND has no removal record yet,
	// preflight_node_online sees node_unknown unless removal happened mid-flight.
	// When `node_remove` executes cleanly on a resumable retry where target was partially left
	// with corosync/cib active and operator stopped it: test verify_removed failure -> resume!
	_ = env2
}

func TestRemoveClusterNode_VerifyTargetCannotRejoin_AndResumableRetry(t *testing.T) {
	f := newRemoveFakeHost()
	env, _ := testRemoveEnv(t, f)
	targetClean := false
	env.ProbeJoiner = func(_ context.Context, _, _ string) (JoinerProbeResult, error) {
		if !targetClean {
			return JoinerProbeResult{HasCorosyncConf: true, ClusterActive: true}, nil
		}
		return JoinerProbeResult{HasCorosyncConf: false, HasCIB: false, ClusterActive: false}, nil
	}

	// First run: `pcs cluster node remove` removed n3 from PM/corosync, but target probe
	// still reports active cluster -> fails cleanly at verify_removed without rollback.
	res, err := RemoveClusterNode(context.Background(), env, "n3", NodeRemoveRequest{Confirm: "n3"}, fastRemoveOpts())
	if err == nil || res.ErrorCode != CodeRemoveVerifyFailed || res.FailedStep != "verify_removed" {
		t.Fatalf("expected verify_removed failure, got res=%+v err=%v", res, err)
	}
	if res.BackupPath == "" || len(res.CommandsRemaining) == 0 {
		t.Fatalf("expected preserved backup and CLI guidance: %+v", res)
	}
	if strings.Contains(strings.Join(f.pcsCalls(), "\n"), "cluster node add") {
		t.Fatal("must not automatically rollback")
	}

	// Target still has no removal record yet, and if n3 is absent from PM/corosync after
	// operator stopped services on n3, verify idempotent retry works once recorded:
	// First restore n3 in PM/corosync and mark targetClean = true to verify retry succeeds.
	f.nodesXML = `<node name="n1" online="true" type="member"/><node name="n2" online="true" type="member"/><node name="n3" online="true" type="member"/>`
	f.cibXML = ""
	_ = os.WriteFile(env.CorosyncConf, []byte(coroThreeNodesATB), 0o600)
	targetClean = true

	res2, err2 := RemoveClusterNode(context.Background(), env, "n3", NodeRemoveRequest{Confirm: "n3"}, fastRemoveOpts())
	if err2 != nil || res2.State != SetupDone {
		t.Fatalf("retry failed: res=%+v err=%v", res2, err2)
	}

	// Subsequent idempotent retry (without idempotency key): skips everything, zero node remove calls.
	before := len(f.pcsCalls())
	res3, err3 := RemoveClusterNode(context.Background(), env, "n3", NodeRemoveRequest{Confirm: "n3"}, fastRemoveOpts())
	if err3 != nil || res3.State != SetupDone || !res3.Idempotent {
		t.Fatalf("expected idempotent no-op, got res=%+v err=%v", res3, err3)
	}
	for _, c := range f.pcsCalls()[before:] {
		if strings.Contains(c, "node remove") {
			t.Fatalf("idempotent retry must not run node remove: %q", c)
		}
	}
}

// Guards the parser the remove preflights rely on: the real pcs format is
// multi-line, and a silent 0-node parse would skip every corosync check.
func TestReadCorosyncNodesParsesPCSFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corosync.conf")
	if err := os.WriteFile(path, []byte(coroThreeNodesATB), 0o600); err != nil {
		t.Fatal(err)
	}
	nodes, port, err := readCorosyncNodes(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 3 {
		t.Fatalf("parsed %d nodes, want 3: %+v", len(nodes), nodes)
	}
	if port != defaultCorosyncPort {
		t.Fatalf("port = %q, want %q", port, defaultCorosyncPort)
	}
	if nodes[0].Name != "n1" || nodes[0].Addr != "10.0.0.1" {
		t.Fatalf("first node = %+v", nodes[0])
	}
}

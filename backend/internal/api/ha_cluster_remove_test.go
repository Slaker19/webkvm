package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"webkvm/internal/audit"
	"webkvm/internal/config"
	"webkvm/internal/ha"
	"webkvm/internal/hainstall"
	"webkvm/internal/sysutil"
)

type apiRemoveFake struct {
	mu             sync.Mutex
	calls          []string
	nodesXML       string
	resourcesXML   string
	cibXML         string
	drbdOut        string
	quorum         string
	servicesActive bool
	pcsErr         error
	failOn         string
	coroPath       string
	coroAfterRem   string
	removeDelay    time.Duration
}

func newAPIRemoveFake() *apiRemoveFake {
	return &apiRemoveFake{
		nodesXML:       `<node name="n1" online="true" type="member"/><node name="n2" online="true" type="member"/><node name="n3" online="true" type="member"/>`,
		resourcesXML:   `<group id="webkvm-cp"><resource id="webkvm-ip" resource_agent="ocf:heartbeat:IPaddr2" role="Started" active="true"><node name="n1"/></resource></group>`,
		quorum:         "true",
		servicesActive: true,
	}
}

func (f *apiRemoveFake) runner() *sysutil.MockCommandRunner {
	return &sysutil.MockCommandRunner{
		Handler: func(_ context.Context, name string, args ...string) ([]byte, error) {
			f.mu.Lock()
			line := name + " " + strings.Join(args, " ")
			f.calls = append(f.calls, line)
			failOn := f.failOn
			pcsErr := f.pcsErr
			delay := f.removeDelay
			f.mu.Unlock()

			if failOn != "" && strings.HasPrefix(line, failOn) {
				return []byte("Error: simulated failure"), errors.New("exit 1")
			}

			switch name {
			case "dpkg-query":
				return []byte("install ok installed"), nil
			case "systemctl":
				args2 := strings.Join(args, " ")
				if args2 == "is-active corosync" || args2 == "is-active pacemaker" {
					f.mu.Lock()
					active := f.servicesActive
					f.mu.Unlock()
					if active {
						return []byte("active\n"), nil
					}
				}
				return []byte("inactive\n"), errors.New("exit 3")
			case "drbdsetup":
				f.mu.Lock()
				out := f.drbdOut
				f.mu.Unlock()
				return []byte(out), nil
			case "pcs":
				if pcsErr != nil {
					return nil, pcsErr
				}
				joined := strings.Join(args, " ")
				switch {
				case joined == "status xml":
					f.mu.Lock()
					nodes := f.nodesXML
					res := f.resourcesXML
					q := f.quorum
					f.mu.Unlock()
					return []byte(`<pacemaker-result><status code="0"/><crm_mon><summary><cluster_name>webkvm-ha</cluster_name><quorum>` + q + `</quorum></summary><nodes>` + nodes + `</nodes><resources>` + res + `</resources></crm_mon></pacemaker-result>`), nil
				case joined == "cluster cib":
					f.mu.Lock()
					cib := f.cibXML
					f.mu.Unlock()
					if cib != "" {
						return []byte(cib), nil
					}
					return []byte(`<cib><configuration><crm_config><cluster_property_set><nvpair name="stonith-enabled" value="true"/><nvpair name="stonith-watchdog-timeout" value="10s"/></cluster_property_set></crm_config><nodes><node uname="n1"/><node uname="n2"/><node uname="n3"/></nodes></configuration></cib>`), nil
				case strings.HasPrefix(joined, "cluster node remove "):
					if delay > 0 {
						time.Sleep(delay)
					}
					f.mu.Lock()
					f.nodesXML = `<node name="n1" online="true" type="member"/><node name="n2" online="true" type="member"/>`
					f.cibXML = `<cib><configuration><crm_config><cluster_property_set><nvpair name="stonith-enabled" value="true"/><nvpair name="stonith-watchdog-timeout" value="10s"/></cluster_property_set></crm_config><nodes><node uname="n1"/><node uname="n2"/></nodes></configuration></cib>`
					if f.coroPath != "" && f.coroAfterRem != "" {
						_ = os.WriteFile(f.coroPath, []byte(f.coroAfterRem), 0o600)
					}
					f.mu.Unlock()
					return []byte("Destroying cluster on hosts: 'n3'...\n"), nil
				}
			}
			return nil, nil
		},
	}
}

const coroThreeATB = `totem {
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

const coroTwoATB = `totem {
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

func setupRemoveAPIHandler(t *testing.T, f *apiRemoveFake) (*Handler, http.Handler, string) {
	t.Helper()
	h, _, dir := haTestHandler(t)
	runner := f.runner()
	prevRunner := sysutil.DefaultRunner
	prevTweak := clusterEnvTweak
	prevRemoveOpts := nodeRemoveOptsTweak
	t.Cleanup(func() {
		sysutil.DefaultRunner = prevRunner
		clusterEnvTweak = prevTweak
		nodeRemoveOptsTweak = prevRemoveOpts
	})

	sysutil.DefaultRunner = runner
	h.cfg = &config.Config{DataDir: dir}
	h.haInstall = hainstall.New(dir, runner)
	auditLogger, err := audit.New(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	h.audit = auditLogger

	hostDir := t.TempDir()
	coroPath := filepath.Join(hostDir, "corosync.conf")
	_ = os.WriteFile(coroPath, []byte(coroThreeATB), 0o600)
	f.coroPath = coroPath
	f.coroAfterRem = coroTwoATB
	_ = os.WriteFile(filepath.Join(hostDir, "cib.xml"), []byte("<cib/>"), 0o600)
	_ = os.WriteFile(filepath.Join(hostDir, "known-hosts"), []byte(`{"known_hosts":{"n1":{},"n2":{},"n3":{"token":"TOK"}}}`), 0o600)
	_ = os.WriteFile(filepath.Join(hostDir, "proc-mounts"), []byte("sysfs /sys sysfs rw 0 0\n"), 0o600)

	clusterEnvTweak = func(e ha.ClusterEnv) ha.ClusterEnv {
		e.CorosyncConf = coroPath
		e.CIBPath = filepath.Join(hostDir, "cib.xml")
		e.PcsKnownHosts = filepath.Join(hostDir, "known-hosts")
		e.ProcMounts = filepath.Join(hostDir, "proc-mounts")
		e.PVEMountPoint = "/etc/pve"
		e.PVECorosync = filepath.Join(hostDir, "pve-corosync.conf")
		e.LookPath = func(string) (string, error) { return "", exec.ErrNotFound }
		e.Hostname = func() (string, error) { return "n1", nil }
		e.LocalIPs = func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("10.0.0.1")} }
		e.LookupHost = func(_ context.Context, host string) ([]string, error) {
			if host == "n3" {
				return []string{"10.0.0.3"}, nil
			}
			return nil, errors.New("nxdomain")
		}
		e.ProbeJoiner = func(context.Context, string, string) (ha.JoinerProbeResult, error) {
			return ha.JoinerProbeResult{HasCorosyncConf: false, HasCIB: false, ClusterActive: false}, nil
		}
		return e
	}
	nodeRemoveOptsTweak = func(o ha.NodeRemoveOptions) ha.NodeRemoveOptions {
		o.Sleep = func(time.Duration) {}
		o.VerifyAttempts = 3
		o.VerifyInterval = 0
		return o
	}

	mux := clusterMux(h)
	mux.Get("/api/jobs/{id}", h.GetDownloadJob)
	mux.Get("/api/jobs/{id}/log", h.GetJobLog)
	return h, withAdmin(mux), hostDir
}

func TestRemoveHAClusterNodeEndpoint_HappyPath_Idempotency_AndAudit(t *testing.T) {
	f := newAPIRemoveFake()
	h, mux, _ := setupRemoveAPIHandler(t, f)

	// Confirmation mismatch -> 400 confirmation_required.
	badConfirm := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n2"}`)
	if badConfirm.Code != http.StatusBadRequest || !strings.Contains(badConfirm.Body.String(), ha.CodeConfirmationRequired) {
		t.Fatalf("bad confirm = %d %s", badConfirm.Code, badConfirm.Body.String())
	}

	// Happy path remove.
	rec := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3","idempotency_key":"rem-n3-1"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("DELETE /nodes/n3 = %d %s", rec.Code, rec.Body.String())
	}
	var accepted map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &accepted)
	jobID, _ := accepted["job_id"].(string)
	if jobID == "" || accepted["id"] != jobID {
		t.Fatalf("missing job_id in 202 body: %s", rec.Body.String())
	}

	job := waitAPIJob(t, mux, jobID)
	if job.Status != "done" || job.Progress != 100 {
		t.Fatalf("expected done job, got %+v", job)
	}
	logRec := doRequest(t, mux, http.MethodGet, "/api/jobs/"+jobID+"/log", "")
	if logRec.Code != http.StatusOK || !strings.Contains(logRec.Body.String(), "pcs cluster node remove n3") {
		t.Fatalf("job log unexpected: %d %s", logRec.Code, logRec.Body.String())
	}

	// Same idempotency_key -> returns same job_id without running another remove.
	recDup := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3","idempotency_key":"rem-n3-1"}`)
	if recDup.Code != http.StatusAccepted {
		t.Fatalf("dup key = %d %s", recDup.Code, recDup.Body.String())
	}
	var dupBody map[string]any
	_ = json.Unmarshal(recDup.Body.Bytes(), &dupBody)
	if dupBody["job_id"] != jobID {
		t.Fatalf("expected same job_id %s, got %v", jobID, dupBody["job_id"])
	}

	// Idempotent retry without idempotency_key after success: no-op job, zero pcs node remove.
	f.mu.Lock()
	callsBefore := len(f.calls)
	f.mu.Unlock()
	recRetry := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3"}`)
	if recRetry.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", recRetry.Code, recRetry.Body.String())
	}
	var retryBody map[string]any
	_ = json.Unmarshal(recRetry.Body.Bytes(), &retryBody)
	retryJob := waitAPIJob(t, mux, retryBody["job_id"].(string))
	if retryJob.Status != "done" {
		t.Fatalf("retry job = %+v", retryJob)
	}
	f.mu.Lock()
	newCalls := append([]string(nil), f.calls[callsBefore:]...)
	f.mu.Unlock()
	for _, c := range newCalls {
		if strings.Contains(c, "node remove") {
			t.Fatalf("idempotent retry must not run node remove: %q", c)
		}
	}

	auditBytes, _ := os.ReadFile(filepath.Join(h.cfg.DataDir, "audit.jsonl"))
	auditText := string(auditBytes)
	if !strings.Contains(auditText, "ha_cluster.node_remove.start") || !strings.Contains(auditText, "ha_cluster.node_remove.finish") {
		t.Fatalf("missing remove audit entries:\n%s", auditText)
	}
}

func TestRemoveHAClusterNodeEndpoint_DoubleSubmitWhileRunning(t *testing.T) {
	f := newAPIRemoveFake()
	f.removeDelay = 120 * time.Millisecond
	_, mux, _ := setupRemoveAPIHandler(t, f)

	rec1 := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3","idempotency_key":"inflight-key"}`)
	if rec1.Code != http.StatusAccepted {
		t.Fatalf("first DELETE = %d %s", rec1.Code, rec1.Body.String())
	}
	var b1 map[string]any
	_ = json.Unmarshal(rec1.Body.Bytes(), &b1)
	jobID := b1["job_id"].(string)

	// Double-submit while job is still running (`removing` state) with same key -> same job_id.
	rec2 := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3","idempotency_key":"inflight-key"}`)
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("double-submit while running = %d %s", rec2.Code, rec2.Body.String())
	}
	var b2 map[string]any
	_ = json.Unmarshal(rec2.Body.Bytes(), &b2)
	if b2["job_id"] != jobID {
		t.Fatalf("expected same job_id %s on double-submit, got %v", jobID, b2["job_id"])
	}

	// Different key while removing -> 409 action_not_allowed (state=removing).
	recOther := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3","idempotency_key":"other-key"}`)
	if recOther.Code != http.StatusConflict || !strings.Contains(recOther.Body.String(), `"code":"action_not_allowed"`) {
		t.Fatalf("different key during removing = %d %s", recOther.Code, recOther.Body.String())
	}

	job := waitAPIJob(t, mux, jobID)
	if job.Status != "done" {
		t.Fatalf("expected done job, got %+v", job)
	}
}

func TestRemoveHAClusterNodeEndpoint_PreflightAndMidFailuresRecordedOnJob(t *testing.T) {
	t.Run("last DRBD replica rejected on job", func(t *testing.T) {
		f := newAPIRemoveFake()
		// Local node is Diskless client, n3 holds the only UpToDate replica ->
		// DRBD connection is healthy (formed) so state machine allows the check,
		// and preflight_drbd_redundancy rejects with last_drbd_replica.
		f.drbdOut = `ha_test_01 node-id:0 role:Secondary
  volume:0 minor:1005 disk:Diskless
  n3 node-id:2 connection:Connected role:Secondary
    volume:0 replication:Established peer-disk:UpToDate
`
		_, mux, _ := setupRemoveAPIHandler(t, f)
		rec := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3"}`)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("DELETE = %d %s", rec.Code, rec.Body.String())
		}
		var b map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &b)
		job := waitAPIJob(t, mux, b["job_id"].(string))
		if job.Status != "error" || job.ErrorCode != ha.CodeLastDRBDReplica {
			t.Fatalf("expected %s, got %+v", ha.CodeLastDRBDReplica, job)
		}
	})

	t.Run("storage redundancy risk rejected on job", func(t *testing.T) {
		f := newAPIRemoveFake()
		f.drbdOut = `linstor_db node-id:0 role:Secondary
  volume:0 minor:1000 disk:UpToDate
  n2 node-id:1 connection:Connecting role:Unknown
    volume:0 replication:Off peer-disk:DUnknown
  n3 node-id:2 connection:Connecting role:Unknown
    volume:0 replication:Off peer-disk:DUnknown
`
		_, mux, _ := setupRemoveAPIHandler(t, f)
		rec := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3"}`)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("DELETE = %d %s", rec.Code, rec.Body.String())
		}
		var b map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &b)
		job := waitAPIJob(t, mux, b["job_id"].(string))
		if job.Status != "error" || job.ErrorCode != ha.CodeStorageRedundancyRisk {
			t.Fatalf("expected %s, got %+v", ha.CodeStorageRedundancyRisk, job)
		}
	})

	t.Run("mid-way failure preserves backup and does not rollback", func(t *testing.T) {
		f := newAPIRemoveFake()
		f.failOn = "pcs cluster node remove"
		_, mux, _ := setupRemoveAPIHandler(t, f)
		rec := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3"}`)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("DELETE = %d %s", rec.Code, rec.Body.String())
		}
		var b map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &b)
		job := waitAPIJob(t, mux, b["job_id"].(string))
		if job.Status != "error" || job.ErrorCode != ha.CodeNodeRemoveFailed {
			t.Fatalf("expected %s, got %+v", ha.CodeNodeRemoveFailed, job)
		}
		resMap, _ := job.Result.(map[string]any)
		if resMap == nil || resMap["backup_path"] == "" {
			t.Fatalf("expected backup_path preserved in job result: %+v", job.Result)
		}
	})
}

func TestRemoveHAClusterNodeEndpoint_AllowedActionsEnforcement_AndRBAC(t *testing.T) {
	t.Run("unknown and degraded reject with 409 action_not_allowed before enqueueing", func(t *testing.T) {
		f := newAPIRemoveFake()
		h, mux, _ := setupRemoveAPIHandler(t, f)

		// Degraded (node offline)
		f.nodesXML = `<node name="n1" online="true" type="member"/><node name="n2" online="false" type="member"/><node name="n3" online="true" type="member"/>`
		recDeg := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3","idempotency_key":"k-deg"}`)
		if recDeg.Code != http.StatusConflict || !strings.Contains(recDeg.Body.String(), `"code":"action_not_allowed"`) ||
			!strings.Contains(recDeg.Body.String(), `"cluster_state":"degraded"`) {
			t.Fatalf("degraded DELETE = %d %s", recDeg.Code, recDeg.Body.String())
		}

		// Unknown (pcs unreachable)
		f.pcsErr = errors.New("pcs unreachable")
		recUnk := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3","idempotency_key":"k-unk"}`)
		if recUnk.Code != http.StatusConflict || !strings.Contains(recUnk.Body.String(), `"code":"action_not_allowed"`) ||
			!strings.Contains(recUnk.Body.String(), `"cluster_state":"unknown"`) {
			t.Fatalf("unknown DELETE = %d %s", recUnk.Code, recUnk.Body.String())
		}

		// Busy check when another HA job is running in formed state
		f.pcsErr = nil
		f.nodesXML = `<node name="n1" online="true" type="member"/><node name="n2" online="true" type="member"/><node name="n3" online="true" type="member"/>`
		hs := h.haState()
		hs.joinRunning.Store(true)
		recBusy := doRequest(t, mux, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3"}`)
		hs.joinRunning.Store(false)
		if recBusy.Code != http.StatusConflict || !strings.Contains(recBusy.Body.String(), "cluster_operation_busy") {
			t.Fatalf("busy DELETE = %d %s", recBusy.Code, recBusy.Body.String())
		}
	})

	t.Run("admin-only RBAC: unauthenticated rejected, admin accepted", func(t *testing.T) {
		f := newAPIRemoveFake()
		r, _, _, adminTok := newHAContractRouter(t, f.runner(), false)

		// No token: the route must never reach the handler.
		rec := doAuthRequest(t, r, "", http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3"}`)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous DELETE = %d %s, want 401", rec.Code, rec.Body.String())
		}
		// Garbage token: same, and a removed admin middleware would let it through.
		rec = doAuthRequest(t, r, "not-a-jwt", http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"n3"}`)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("bad-token DELETE = %d %s, want 401", rec.Code, rec.Body.String())
		}
		// Positive control: an admin token must pass authN/authZ. Wrong
		// confirmation makes the handler answer 400 before any job is queued.
		rec = doAuthRequest(t, r, adminTok, http.MethodDelete, "/api/modules/ha/cluster/nodes/n3", `{"confirm":"wrong"}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("admin DELETE = %d %s, want 400 from the handler (401/403 = authZ rejects admin)", rec.Code, rec.Body.String())
		}
	})
}

// Regression: the mutual "is the other operation running" checks used to nest
// joinMu and removeMu in opposite orders (AB-BA). With the old code this hangs.
func TestJoinAndRemoveRunningChecksDoNotDeadlock(t *testing.T) {
	h, _, _ := setupRemoveAPIHandler(t, newAPIRemoveFake())
	hs := h.haState()

	done := make(chan struct{}, 2)
	start := make(chan struct{})
	go func() {
		<-start
		hs.joinMu.Lock()
		_ = h.removeOperationRunning()
		hs.joinMu.Unlock()
		done <- struct{}{}
	}()
	go func() {
		<-start
		hs.removeMu.Lock()
		_ = h.joinOperationRunning()
		hs.removeMu.Unlock()
		done <- struct{}{}
	}()
	close(start)
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("deadlock: join/remove mutual checks never returned")
		}
	}
}

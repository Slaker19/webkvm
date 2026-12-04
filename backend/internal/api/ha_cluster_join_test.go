package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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
	"webkvm/internal/models"
	"webkvm/internal/sysutil"
)

type apiJoinFake struct {
	mu         sync.Mutex
	calls      []string
	ptyInputs  []string
	nodeJoined bool
	nodeOnline bool
	authOut    string
	authErr    error
	lookupFail bool
	verifies   []string
}

// n3PCSDFingerprint is the SHA-256 of the pcsd certificate the simulated n3
// presents, as the administrator would read it on the node.
var n3PCSDFingerprint = strings.Repeat("a1", 32)

func (f *apiJoinFake) credentialDeliveries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, "pcsd exchange") {
			n++
		}
	}
	return n
}

func (f *apiJoinFake) runner() *sysutil.MockCommandRunner {
	return &sysutil.MockCommandRunner{
		Handler: func(_ context.Context, name string, args ...string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			line := name + " " + strings.Join(args, " ")
			f.calls = append(f.calls, line)
			switch name {
			case "dpkg-query":
				return []byte("install ok installed"), nil
			case "systemctl":
				return []byte("inactive\n"), errors.New("exit 3")
			case "timedatectl":
				return []byte("yes\n"), nil
			case "corosync":
				return []byte("Corosync Cluster Engine, version '3.1.8'\n"), nil
			case "pacemakerd":
				return []byte("Pacemaker 2.1.8\n"), nil
			case "pcs":
				joined := strings.Join(args, " ")
				switch {
				case joined == "--version":
					return []byte("0.12.0\n"), nil
				case joined == "status xml":
					nodes := `<node name="n1" online="true" type="member"/><node name="n2" online="true" type="member"/>`
					if f.nodeJoined {
						on := "false"
						if f.nodeOnline {
							on = "true"
						}
						nodes += `<node name="n3" online="` + on + `" type="member"/>`
					}
					return []byte(`<pacemaker-result><status code="0"/><crm_mon><summary><cluster_name>c</cluster_name><quorum>true</quorum></summary><nodes>` + nodes + `</nodes></crm_mon></pacemaker-result>`), nil
				case joined == "cluster cib":
					return []byte(`<cib><configuration><crm_config><cluster_property_set><nvpair name="stonith-enabled" value="true"/><nvpair name="stonith-watchdog-timeout" value="10s"/></cluster_property_set></crm_config><nodes><node uname="n1"/><node uname="n2"/></nodes></configuration></cib>`), nil
				case strings.HasPrefix(joined, "cluster node add "):
					f.nodeJoined = true
					return []byte("added\n"), nil
				}
			}
			return nil, nil
		},
		PTYHandler: func(_ context.Context, name string, input []byte, args ...string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.calls = append(f.calls, name+" "+strings.Join(args, " "))
			f.ptyInputs = append(f.ptyInputs, string(input))
			if f.authErr != nil {
				return []byte(f.authOut), f.authErr
			}
			return []byte("Authorized\n"), nil
		},
	}
}

func setupJoinAPIHandler(t *testing.T, f *apiJoinFake) (*Handler, http.Handler, *bytes.Buffer) {
	t.Helper()
	h, _, dir := haTestHandler(t)
	runner := f.runner()
	prevRunner := sysutil.DefaultRunner
	prevTweak := clusterEnvTweak
	prevJoinOpts := nodeJoinOptsTweak
	prevLogger := slog.Default()
	t.Cleanup(func() {
		sysutil.DefaultRunner = prevRunner
		clusterEnvTweak = prevTweak
		nodeJoinOptsTweak = prevJoinOpts
		slog.SetDefault(prevLogger)
	})

	var logBuf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))

	sysutil.DefaultRunner = runner
	h.cfg = &config.Config{DataDir: dir}
	h.haInstall = hainstall.New(dir, runner)
	auditLogger, err := audit.New(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	h.audit = auditLogger

	hostDir := t.TempDir()
	coro := "totem { cluster_name: c }\nnodelist {\n  node {\n    ring0_addr: 10.0.0.1\n    name: n1\n  }\n  node {\n    ring0_addr: 10.0.0.2\n    name: n2\n  }\n}\n"
	_ = os.WriteFile(filepath.Join(hostDir, "corosync.conf"), []byte(coro), 0o600)
	_ = os.WriteFile(filepath.Join(hostDir, "known-hosts"), []byte(`{"known_hosts":{"n1":{},"n2":{},"n3":{"token":"TOK"}}}`), 0o600)
	_ = os.WriteFile(filepath.Join(hostDir, "proc-mounts"), []byte("sysfs /sys sysfs rw 0 0\n"), 0o600)

	clusterEnvTweak = func(e ha.ClusterEnv) ha.ClusterEnv {
		e.CorosyncConf = filepath.Join(hostDir, "corosync.conf")
		e.CIBPath = filepath.Join(hostDir, "cib.xml")
		e.PcsKnownHosts = filepath.Join(hostDir, "known-hosts")
		e.ProcMounts = filepath.Join(hostDir, "proc-mounts")
		e.PVEMountPoint = "/etc/pve"
		e.PVECorosync = filepath.Join(hostDir, "pve-corosync.conf")
		e.LookPath = func(string) (string, error) { return "", exec.ErrNotFound }
		e.Hostname = func() (string, error) { return "n1", nil }
		e.LocalIPs = func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("10.0.0.1")} }
		e.LookupHost = func(_ context.Context, host string) ([]string, error) {
			if f.lookupFail {
				return nil, errors.New("nxdomain")
			}
			if host == "n3" {
				return []string{"10.0.0.3"}, nil
			}
			return nil, errors.New("nxdomain")
		}
		e.LookupAddr = func(_ context.Context, addr string) ([]string, error) {
			if addr == "10.0.0.3" {
				return []string{"n3.lab."}, nil
			}
			return nil, errors.New("no ptr")
		}
		e.DialCheck = func(context.Context, string, string) error { return nil }
		// Double of the pinned /remote/auth exchange (the channel itself is
		// tested in internal/ha against localhost TLS peers): n3's pcsd
		// presents the certificate whose SHA-256 is n3PCSDFingerprint.
		e.PCSDAuthExchange = func(_ context.Context, host, addr, expectedFP, _, password string) (string, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.verifies = append(f.verifies, host+"@"+addr+"="+expectedFP)
			if host != "n3" || addr != "10.0.0.3" || expectedFP != n3PCSDFingerprint {
				return "", &ha.CodedError{ErrCode: ha.CodePCSPinMismatch, Message: "fingerprint mismatch"}
			}
			f.ptyInputs = append(f.ptyInputs, password)
			f.calls = append(f.calls, "pcsd exchange "+host)
			if f.authErr != nil {
				return "", &ha.CodedError{ErrCode: "pcs_host_auth_failed", Message: f.authOut}
			}
			return "tok-" + host, nil
		}
		e.PCSDRegisterKnownHosts = func(context.Context, []ha.PCSDKnownHost) error { return nil }
		e.ProbeJoiner = func(context.Context, string, string) (ha.JoinerProbeResult, error) {
			synced := true
			return ha.JoinerProbeResult{
				PCSVersion:       "0.12.0",
				CorosyncVersion:  "3.1.8",
				PacemakerVersion: "2.1.8",
				TimeSynced:       &synced,
			}, nil
		}
		return e
	}
	nodeJoinOptsTweak = func(o ha.NodeJoinOptions) ha.NodeJoinOptions {
		o.Sleep = func(time.Duration) {}
		o.VerifyAttempts = 3
		o.VerifyInterval = 0
		return o
	}

	mux := clusterMux(h)
	mux.Get("/api/jobs/{id}", h.GetDownloadJob)
	mux.Get("/api/jobs/{id}/log", h.GetJobLog)
	return h, withAdmin(mux), &logBuf
}

func waitAPIJob(t *testing.T, mux http.Handler, jobID string) models.DownloadJob {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rec := doRequest(t, mux, http.MethodGet, "/api/jobs/"+jobID, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/jobs/%s = %d %s", jobID, rec.Code, rec.Body.String())
		}
		var job models.DownloadJob
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		if job.Status == "done" || job.Status == "error" {
			return job
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for job %s", jobID)
	return models.DownloadJob{}
}

func TestAuthHAClusterHostsEndpoint_AndSecretRedaction(t *testing.T) {
	f := &apiJoinFake{}
	h, mux, logBuf := setupJoinAPIHandler(t, f)
	secret := "TopSecretPass!77"

	rec := doRequest(t, mux, http.MethodPost, "/api/modules/ha/cluster/auth", `{"nodes":[{"host":"n3","address":"10.0.0.3","username":"hacluster","password":"`+secret+`","pcsd_fingerprint":"`+n3PCSDFingerprint+`"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("auth = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("password leaked in response: %s", rec.Body.String())
	}

	// The approved identity was persisted: later requests need no fingerprint.
	// Failure case where pcs output echoes the password: must never leak in response, audit, or slog.
	f.authErr = errors.New("exit 1")
	f.authOut = "Password: " + secret + " rejected"
	failRec := doRequest(t, mux, http.MethodPost, "/api/modules/ha/cluster/auth", `{"host":"n3","password":"`+secret+`"}`)
	if failRec.Code != http.StatusBadGateway {
		t.Fatalf("failed auth = %d %s", failRec.Code, failRec.Body.String())
	}
	var errEnv map[string]string
	_ = json.Unmarshal(failRec.Body.Bytes(), &errEnv)
	if errEnv["code"] != "pcs_host_auth_failed" || strings.Contains(failRec.Body.String(), secret) {
		t.Fatalf("unexpected error envelope or leak: %s", failRec.Body.String())
	}

	auditBytes, _ := os.ReadFile(filepath.Join(h.cfg.DataDir, "audit.jsonl"))
	for _, blob := range []string{string(auditBytes), logBuf.String(), strings.Join(f.calls, "\n")} {
		if strings.Contains(blob, secret) {
			t.Fatalf("password leaked in logs/audit/calls: %s", blob)
		}
	}
}

// Audit finding #8 at the HTTP boundary: without an approved pcsd identity, or
// with a peer that does not match it, the password never reaches pcs.
func TestAuthHAClusterHostsEndpoint_RequiresApprovedPCSDIdentity(t *testing.T) {
	f := &apiJoinFake{}
	_, mux, _ := setupJoinAPIHandler(t, f)

	cases := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"missing", `{"host":"n3","password":"pw"}`, http.StatusConflict, ha.CodePCSPinMissing},
		{"mismatch", `{"host":"n3","password":"pw","pcsd_fingerprint":"` + strings.Repeat("b2", 32) + `"}`, http.StatusConflict, ha.CodePCSPinMismatch},
		{"invalid", `{"host":"n3","password":"pw","pcsd_fingerprint":"nope"}`, http.StatusBadRequest, ha.CodePCSPinInvalid},
	}
	for _, tc := range cases {
		rec := doRequest(t, mux, http.MethodPost, "/api/modules/ha/cluster/auth", tc.body)
		var env map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		if rec.Code != tc.status || env["code"] != tc.code {
			t.Fatalf("%s: got %d %s, want %d %s", tc.name, rec.Code, rec.Body.String(), tc.status, tc.code)
		}
		if n := f.credentialDeliveries(); n != 0 {
			t.Fatalf("%s: password delivered %d times without a verified identity", tc.name, n)
		}
	}

	// Rotation needs the explicit flag even after a valid approval.
	ok := doRequest(t, mux, http.MethodPost, "/api/modules/ha/cluster/auth", `{"host":"n3","password":"pw","pcsd_fingerprint":"`+n3PCSDFingerprint+`"}`)
	if ok.Code != http.StatusOK {
		t.Fatalf("approved auth = %d %s", ok.Code, ok.Body.String())
	}
	rot := doRequest(t, mux, http.MethodPost, "/api/modules/ha/cluster/auth", `{"host":"n3","password":"pw","pcsd_fingerprint":"`+strings.Repeat("c3", 32)+`"}`)
	if rot.Code != http.StatusConflict || !strings.Contains(rot.Body.String(), ha.CodePCSPinMismatch) {
		t.Fatalf("unconfirmed rotation = %d %s", rot.Code, rot.Body.String())
	}
	if n := f.credentialDeliveries(); n != 1 {
		t.Fatalf("credential deliveries = %d, want 1", n)
	}
}

func TestAddHAClusterNodeEndpoint_AsyncJobAndIdempotentRetry(t *testing.T) {
	f := &apiJoinFake{nodeOnline: true}
	_, mux, _ := setupJoinAPIHandler(t, f)

	rec := doRequest(t, mux, http.MethodPost, "/api/modules/ha/cluster/nodes", `{"host":"n3","address":"10.0.0.3","idempotency_key":"join-n3-1"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /nodes = %d %s", rec.Code, rec.Body.String())
	}
	var accepted map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &accepted)
	jobID, _ := accepted["job_id"].(string)
	if jobID == "" || accepted["id"] != jobID {
		t.Fatalf("missing job_id/id in 202 body: %s", rec.Body.String())
	}

	job := waitAPIJob(t, mux, jobID)
	if job.Status != "done" || job.Progress != 100 {
		t.Fatalf("expected done job, got %+v", job)
	}
	logRec := doRequest(t, mux, http.MethodGet, "/api/jobs/"+jobID+"/log", "")
	if logRec.Code != http.StatusOK || !strings.Contains(logRec.Body.String(), "pcs cluster node add n3") {
		t.Fatalf("job log unexpected: %d %s", logRec.Code, logRec.Body.String())
	}

	// Same idempotency_key returns existing job without launching another.
	recDupKey := doRequest(t, mux, http.MethodPost, "/api/modules/ha/cluster/nodes", `{"host":"n3","address":"10.0.0.3","idempotency_key":"join-n3-1"}`)
	if recDupKey.Code != http.StatusAccepted {
		t.Fatalf("dup key = %d %s", recDupKey.Code, recDupKey.Body.String())
	}
	var dupBody map[string]any
	_ = json.Unmarshal(recDupKey.Body.Bytes(), &dupBody)
	if dupBody["job_id"] != jobID {
		t.Fatalf("expected same job_id %s, got %v", jobID, dupBody["job_id"])
	}

	// Retry without idempotency_key after success: runs idempotent no-op without calling `pcs cluster node add` again.
	callsBefore := len(f.calls)
	recRetry := doRequest(t, mux, http.MethodPost, "/api/modules/ha/cluster/nodes", `{"host":"n3","address":"10.0.0.3"}`)
	if recRetry.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", recRetry.Code, recRetry.Body.String())
	}
	var retryBody map[string]any
	_ = json.Unmarshal(recRetry.Body.Bytes(), &retryBody)
	retryJob := waitAPIJob(t, mux, retryBody["job_id"].(string))
	if retryJob.Status != "done" {
		t.Fatalf("retry job = %+v", retryJob)
	}
	for _, c := range f.calls[callsBefore:] {
		if strings.Contains(c, "node add") {
			t.Fatalf("idempotent retry duplicated node add: %q", c)
		}
	}
}

func TestAddHAClusterNodeEndpoint_PreflightFailureRecordedOnJob(t *testing.T) {
	f := &apiJoinFake{nodeOnline: true, lookupFail: true}
	_, mux, _ := setupJoinAPIHandler(t, f)

	rec := doRequest(t, mux, http.MethodPost, "/api/modules/ha/cluster/nodes", `{"host":"n3","address":"10.0.0.3"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /nodes = %d %s", rec.Code, rec.Body.String())
	}
	var accepted map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &accepted)
	job := waitAPIJob(t, mux, accepted["job_id"].(string))
	if job.Status != ha.SetupFailed && job.Status != "error" || job.ErrorCode != ha.CodeDNSIncoherent {
		t.Fatalf("expected error with %s, got %+v", ha.CodeDNSIncoherent, job)
	}
}

func TestAddHAClusterNodeEndpoint_BusyAndAdminGated(t *testing.T) {
	f := &apiJoinFake{nodeOnline: true}
	h, mux, _ := setupJoinAPIHandler(t, f)

	// Hold a running join flag to verify single-flight 409 cluster_operation_busy.
	hs := h.haState()
	hs.joinRunning.Store(true)

	rec := doRequest(t, mux, http.MethodPost, "/api/modules/ha/cluster/nodes", `{"host":"n3","address":"10.0.0.3"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "cluster_operation_busy") {
		t.Fatalf("expected 409 cluster_operation_busy, got %d %s", rec.Code, rec.Body.String())
	}

	hs.joinRunning.Store(false)

	// Admin-only check via real router.
	r, _, _, adminTok := newHAContractRouter(t, f.runner(), false)
	for _, rt := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/modules/ha/cluster/auth", `{"host":"n3","password":"secret"}`},
		{http.MethodPost, "/api/modules/ha/cluster/nodes", `{"host":"n3","address":"10.0.0.3"}`},
	} {
		if rec := doAuthRequest(t, r, "", rt.method, rt.path, rt.body); rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s %s = %d, want 401", rt.method, rt.path, rec.Code)
		}
		if rec := doAuthRequest(t, r, "not-a-jwt", rt.method, rt.path, rt.body); rec.Code != http.StatusUnauthorized {
			t.Fatalf("bad-token %s %s = %d, want 401 (missing admin middleware?)", rt.method, rt.path, rec.Code)
		}
		// Positive control: the admin token must pass authZ. Send an invalid body
		// so the handler rejects on validation and no background job is started
		// (a live job would outlive the test and race its cleanup).
		bad := `{"host":"bad host!","address":"10.0.0.3","password":"x"}`
		if rec := doAuthRequest(t, r, adminTok, rt.method, rt.path, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("admin %s %s = %d %s, want 400 from the handler (401/403 = authZ rejects admin)",
				rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
}

// A retry that carries the same idempotency key while the join is still running
// must get the job it already created. The state machine refuses ActionJoinNode
// during a join, so the replay has to be checked before the state gate —
// otherwise the idempotency contract is a lie exactly when it matters.
func TestAddHAClusterNodeReplaysInFlightJobInsteadOfRefusing(t *testing.T) {
	f := &apiJoinFake{}
	h, mux, _ := setupJoinAPIHandler(t, f)
	hs := h.haState()

	const host = "n3"
	const idem = "retry-while-in-flight"
	job := &models.DownloadJob{
		ID:       "job_inflight_replay",
		Name:     "ha_cluster_node_add:" + host,
		Status:   "running",
		Progress: 42,
	}
	storeJob(job)

	hs.joinMu.Lock()
	hs.joinIdem = map[string]string{host + "\x00" + idem: job.ID}
	hs.joinRunning.Store(true)
	hs.joinJobID = job.ID
	hs.joinMu.Unlock()

	rec := doRequest(t, mux, http.MethodPost, "/api/modules/ha/cluster/nodes",
		`{"host":"n3","address":"10.0.0.3","idempotency_key":"`+idem+`"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry while in flight = %d %s, want 202 with the existing job", rec.Code, rec.Body.String())
	}
	var accepted struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	if accepted.JobID != job.ID {
		t.Fatalf("job_id = %q, want %q (a retry must not queue a second join)", accepted.JobID, job.ID)
	}
}

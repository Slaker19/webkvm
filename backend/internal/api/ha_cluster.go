package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/audit"
	"webkvm/internal/ha"
	"webkvm/internal/hainstall"
	"webkvm/internal/models"
	"webkvm/internal/nodes"
	"webkvm/internal/sysutil"
)

// haClusterState is the lazily created per-process state of the cluster
// wizard: the single-flight setup/join jobs and the fencing-test mutex.
type haClusterState struct {
	once          sync.Once
	setup         *ha.SetupManager
	fence         ha.FenceTester
	opLock        sync.Mutex // serialises standby/unstandby
	joinMu        sync.Mutex
	joinRunning   atomic.Bool // atomic so a join can check a remove (and vice versa) without nesting mutexes
	joinJobID     string
	joinIdem      map[string]string
	removeMu      sync.Mutex
	removeRunning atomic.Bool
	removeJobID   string
	removeIdem    map[string]string
}

func (h *Handler) clusterSetup() *ha.SetupManager {
	hs := h.haState()
	hs.once.Do(func() { hs.setup = ha.NewSetupManager(h.dataDir()) })
	return hs.setup
}

// haPackagesReady is true when the packages are installed (or partial with
// nothing missing and no unit that still needs the operator).
func (h *Handler) haPackagesReady(ctx context.Context) bool {
	if h.haInstall == nil {
		return false
	}
	s := h.haInstall.Reconcile(ctx)
	switch s.State {
	case hainstall.StateInstalled:
		return true
	case hainstall.StatePartial:
		return len(s.Missing) == 0 && len(s.UnitsActive) == 0
	}
	return false
}

func (h *Handler) requireHAPackages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		if !h.haPackagesReady(ctx) {
			jsonErrCode(w, http.StatusConflict, "module_not_installed",
				"the Cluster and HA packages are not installed on this node; install them from Nodes")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// clusterEnvTweak lets tests redirect host paths to a temp tree.
var clusterEnvTweak func(ha.ClusterEnv) ha.ClusterEnv

// pveEnvTweak lets tests redirect Proxmox detection seams independently of
// ClusterEnv (e.g. in TestMain on a Proxmox dev host).
var pveEnvTweak func(ha.PVEEnv) ha.PVEEnv

// nodeJoinOptsTweak lets tests skip the 5s verification sleep.
var nodeJoinOptsTweak func(ha.NodeJoinOptions) ha.NodeJoinOptions

// nodeRemoveOptsTweak lets tests skip the 5s verification sleep.
var nodeRemoveOptsTweak func(ha.NodeRemoveOptions) ha.NodeRemoveOptions

func (h *Handler) clusterEnv() ha.ClusterEnv {
	env := ha.DefaultClusterEnv(sysutil.DefaultRunner)
	if dir := h.dataDir(); dir != "" {
		env.DataDir = dir
		env.BackupDir = filepath.Join(dir, "ha-backups")
	}

	if h.settings != nil {
		env.ClusterCIDR = strings.TrimSpace(h.settings.GetString("ha.cluster_cidr"))
	}
	env.RemoteRun = h.remoteRun
	if clusterEnvTweak != nil {
		env = clusterEnvTweak(env)
	}
	return env
}

// remoteRun executes a command on a registered node over its managed SSH
// channel. Only the local node acts on its own files otherwise.
func (h *Handler) remoteRun(ctx context.Context, host, command string) (string, error) {
	if h.nodes == nil {
		return "", errors.New("node registry is not available")
	}
	var target nodes.Node
	found := false
	for _, n := range h.nodes.List() {
		if strings.EqualFold(n.Name, host) || strings.EqualFold(nodeHost(n), host) {
			target, found = n, true
			break
		}
	}
	if !found {
		return "", fmt.Errorf("%s is not a registered node; register it to let WebKVM act on it", host)
	}
	store := h.sshKeys
	if store == nil && h.cfg != nil {
		store = nodes.SharedSSHKeyStore(h.cfg.DataDir)
	}
	d, err := nodes.NewSSHDialer(store, target)
	if err != nil {
		return "", err
	}
	defer d.Close()
	return d.Run(ctx, command, 30*time.Second)
}

// nodeHost is the hostname part of a node URI (qemu+ssh://root@host/system).
func nodeHost(n nodes.Node) string {
	u, err := url.Parse(n.URI)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return u.Hostname()
}

func (h *Handler) pveEnv() ha.PVEEnv {
	env := ha.DefaultPVEEnv(sysutil.DefaultRunner)
	if clusterEnvTweak != nil {
		ce := clusterEnvTweak(ha.DefaultClusterEnv(sysutil.DefaultRunner))
		env.Runner = ce.Runner
		env.ProcMounts = ce.ProcMounts
		env.PVEMountPoint = ce.PVEMountPoint
		env.PVECorosync = ce.PVECorosync
		env.CorosyncConf = ce.CorosyncConf
		env.LookPath = ce.LookPath
	}
	if pveEnvTweak != nil {
		env = pveEnvTweak(env)
	}
	return env
}

// refuseIfProxmoxManaged blocks HA mutations with 409 PROXMOX_MANAGED when the
// host runs Proxmox VE's own cluster stack or when detection fails (fail-closed).
func (h *Handler) refuseIfProxmoxManaged(w http.ResponseWriter, ctx context.Context) bool {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pve, err := ha.PVEManaged(pctx, h.pveEnv())
	if err != nil || pve {
		jsonErrCode(w, http.StatusConflict, ha.CodeProxmoxManaged, ha.ProxmoxManagedMessage)
		return true
	}
	return false
}

func (h *Handler) otherClusterOperationRunning() bool {
	if h.haInstall != nil && h.haInstall.Busy() {
		return true
	}
	hs := h.haState()
	if hs.setup != nil && hs.setup.Snapshot().State == ha.SetupRunning {
		return true
	}
	if hs.fence.Busy() {
		return true
	}
	if !hs.opLock.TryLock() {
		return true
	}
	hs.opLock.Unlock()
	return ha.AnyOperationRunning()
}

func (h *Handler) joinOperationRunning() bool {
	return h.haState().joinRunning.Load()
}

func (h *Handler) removeOperationRunning() bool {
	return h.haState().removeRunning.Load()
}

func (h *Handler) clusterOperationRunning() bool {
	if h.joinOperationRunning() || h.removeOperationRunning() {
		return true
	}
	return h.otherClusterOperationRunning()
}

func (h *Handler) auditHA(r *http.Request, action, resource string, detail map[string]any) {
	if h.audit != nil {
		h.audit.Log(auditFor(r, action, resource, detail))
	}
}

func nodeNames(req ha.ClusterRequest) []string {
	out := make([]string, 0, len(req.Nodes))
	for _, n := range req.Nodes {
		out = append(out, n.Name)
	}
	return out
}

// PlanHACluster validates a cluster layout and probes this node. Read-only.
func (h *Handler) PlanHACluster(w http.ResponseWriter, r *http.Request) {
	if h.refuseIfProxmoxManaged(w, r.Context()) {
		return
	}
	var req ha.ClusterRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErrCode(w, http.StatusBadRequest, "invalid_body", "the request body is not valid JSON")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	jsonResp(w, http.StatusOK, h.clusterEnv().Plan(ctx, req))
}

// SetupHACluster starts the formation job. Refuses (409) unless the plan is
// clean; cluster_exists is reported with its own code.
func (h *Handler) SetupHACluster(w http.ResponseWriter, r *http.Request) {
	if h.refuseIfProxmoxManaged(w, r.Context()) {
		return
	}
	if h.enforceAllowedAction(w, r, ha.ActionFormCluster) {
		return
	}
	var req ha.ClusterRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErrCode(w, http.StatusBadRequest, "invalid_body", "the request body is not valid JSON")
		return
	}
	if !req.Confirm {
		jsonErrCode(w, http.StatusBadRequest, "confirmation_required", "forming a cluster requires confirm=true")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	plan := h.clusterEnv().Plan(ctx, req)
	cancel()
	if !plan.OK {
		code := "plan_blocked"
		for _, b := range plan.Blockers {
			if b == ha.CodeClusterExists {
				code = ha.CodeClusterExists
			}
		}
		jsonResp(w, http.StatusConflict, map[string]any{
			"error": "the plan has blockers; nothing was changed", "code": code, "blockers": plan.Blockers,
		})
		return
	}
	actor, role, ip := audit.FromRequest(r)
	detail := map[string]any{"cluster_name": req.ClusterName, "nodes": nodeNames(req), "sbd_enable": req.SBDEnabled(), "enable_on_boot": req.EnableOnBoot}
	mgr := h.clusterSetup()
	err := mgr.Start(h.clusterEnv(), req, func(final ha.SetupStatus) {
		_ = ha.ClearTransition(h.dataDir())
		if h.audit == nil {
			return
		}
		d := map[string]any{"cluster_name": req.ClusterName, "state": final.State, "failed_step": final.FailedStep}
		h.audit.Log(audit.Entry{User: actor, Role: role, IP: ip, Action: "ha_cluster.setup.finish", Resource: "ha", Detail: d})
	})
	if err != nil {
		if errors.Is(err, ha.ErrSetupBusy) {
			jsonErrCode(w, http.StatusConflict, "setup_busy", err.Error())
			return
		}
		jsonErr(w, http.StatusInternalServerError, "could not start the setup")
		return
	}
	snap := mgr.Snapshot()
	_ = ha.SaveTransition(h.dataDir(), ha.ActiveTransition{Kind: "setup", JobID: snap.JobID})
	h.auditHA(r, "ha_cluster.setup.start", "ha", detail)
	jsonResp(w, http.StatusAccepted, snap)
}

// haClusterStatusResponse bundles the formation job snapshot with the
// server-derived cluster lifecycle state derived fresh on every call.
type haClusterStatusResponse struct {
	ha.SetupStatus
	ClusterState ha.ClusterStateView `json:"cluster_state"`
}

// probeClusterStateForStatus derives the cluster lifecycle state for the
// status endpoint using the transition lock already tracked by haClusterState.
func (h *Handler) probeClusterStateForStatus(ctx context.Context) ha.ClusterStateView {
	env := h.clusterEnv()
	hs := h.haState()
	hs.joinMu.Lock()
	joinRunning := hs.joinRunning.Load()
	joinJobID := hs.joinJobID
	hs.joinMu.Unlock()
	hs.removeMu.Lock()
	removeRunning := hs.removeRunning.Load()
	removeJobID := hs.removeJobID
	hs.removeMu.Unlock()

	var transition *ha.ActiveTransition
	// Active in-process remove, join or setup takes precedence over any disk marker.
	if removeRunning && removeJobID != "" {
		transition = &ha.ActiveTransition{Kind: "remove", JobID: removeJobID}
	} else if joinRunning && joinJobID != "" {
		transition = &ha.ActiveTransition{Kind: "join", JobID: joinJobID}
	} else if hs.setup != nil && hs.setup.Snapshot().State == ha.SetupRunning {
		ss := hs.setup.Snapshot()
		transition = &ha.ActiveTransition{Kind: "setup", JobID: ss.JobID}
	} else if dir := h.dataDir(); dir != "" {
		// Fall back to any disk-persisted marker left by a previous process.
		if tr, ok := ha.LoadTransition(dir); ok {
			tr.Interrupted = true // from a previous process — treat as interrupted
			transition = tr
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	view := ha.ProbeClusterState(probeCtx, env, ha.ClusterStateProbeOptions{
		Transition:    transition,
		SkipDRBDProbe: false,
	})
	// Pins live on disk, so the pure derivation cannot see them.
	if len(view.NodeNames) > 0 {
		view.PCSDPins = ha.PCSDPinStatus(env, view.NodeNames)
		view.PCSDIdentity = ha.PCSDIdentityStates(env, view.NodeNames)
	}
	return view
}

// GetHAClusterStatus returns the formation job snapshot AND the server-derived
// cluster lifecycle state. The cluster_state field is derived fresh on every
// call; it is never cached between requests.
// hostsFixBackupRoot is where ApplyHostsFix keeps the files it replaced. The
// revert endpoint only accepts directories under it.
func (h *Handler) hostsFixBackupRoot() string {
	return filepath.Join(h.dataDir(), "ha-hosts-backups")
}

// ApplyHAHostsFix maps this node's hostname to its real address in /etc/hosts
// and installs the cloud-init drop-in that stops it rewriting the file. The
// cluster plan blocks with self_resolution when cloud-init left the hostname on
// 127.0.1.1, and the operator had no way to fix it from the panel.
func (h *Handler) ApplyHAHostsFix(w http.ResponseWriter, r *http.Request) {
	if h.refuseIfProxmoxManaged(w, r.Context()) {
		return
	}
	res, err := h.clusterEnv().ApplyHostsFix(h.hostsFixBackupRoot())
	if err != nil {
		jsonErrCode(w, http.StatusInternalServerError, "hosts_fix_failed", err.Error())
		return
	}
	h.auditHA(r, "ha_cluster.hosts_fix", "ha", map[string]any{
		"real_addr": res.RealAddr, "hosts_changed": res.HostsChanged,
		"dropin_written": res.DropInWritten, "backup_dir": res.BackupDir,
	})
	jsonResp(w, http.StatusOK, map[string]any{
		"real_addr":      res.RealAddr,
		"hosts_changed":  res.HostsChanged,
		"dropin_written": res.DropInWritten,
		"dropin_skipped": res.DropInSkipped,
		"backup_dir":     res.BackupDir,
	})
}

// RevertHAHostsFix restores /etc/hosts and the cloud-init drop-in from a
// backup directory created by ApplyHAHostsFix.
func (h *Handler) RevertHAHostsFix(w http.ResponseWriter, r *http.Request) {
	if h.refuseIfProxmoxManaged(w, r.Context()) {
		return
	}
	var req struct {
		BackupDir string `json:"backup_dir"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErrCode(w, http.StatusBadRequest, "invalid_body", "the request body is not valid JSON")
		return
	}
	root := h.hostsFixBackupRoot()
	clean := filepath.Clean(req.BackupDir)
	if rel, err := filepath.Rel(root, clean); err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		jsonErrCode(w, http.StatusBadRequest, "invalid_backup_dir",
			"backup_dir must be one of the directories this node created under "+root)
		return
	}
	if err := h.clusterEnv().RevertHostsFix(root, clean); err != nil {
		jsonErrCode(w, http.StatusInternalServerError, "hosts_revert_failed", err.Error())
		return
	}
	h.auditHA(r, "ha_cluster.hosts_fix.revert", "ha", map[string]any{"backup_dir": clean})
	jsonResp(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) GetHAClusterStatus(w http.ResponseWriter, r *http.Request) {
	snap := h.clusterSetup().Snapshot()
	cs := h.probeClusterStateForStatus(r.Context())
	jsonResp(w, http.StatusOK, haClusterStatusResponse{SetupStatus: snap, ClusterState: cs})
}

func writeActionNotAllowed(w http.ResponseWriter, cs ha.ClusterStateView, action string) {
	codes := make([]string, 0, len(cs.Reasons))
	for _, re := range cs.Reasons {
		codes = append(codes, re.Code)
	}
	detail := map[string]any{
		"error":           "this action is not allowed in the current cluster state",
		"code":            "action_not_allowed",
		"action":          action,
		"cluster_state":   cs.State,
		"allowed_actions": cs.AllowedActions,
	}
	if len(codes) > 0 {
		detail["reasons"] = codes
	}
	jsonResp(w, http.StatusConflict, detail)
}

// enforceAllowedAction probes the cluster state and rejects the request with
// 409 action_not_allowed if the given action is not in allowedActions for the
// current state. Returns true when the request was rejected (caller must
// return). Fail-closed: unknown state blocks all mutations.
func (h *Handler) enforceAllowedAction(w http.ResponseWriter, r *http.Request, action string) bool {
	cs := h.probeClusterStateForStatus(r.Context())
	if cs.ActionAllowed(action) {
		return false
	}
	writeActionNotAllowed(w, cs, action)
	return true
}

func recordJobProgressLog(jobID, stage, logLine string, pct float64, progress func(float64, string)) {
	progress(pct, stage)
	if logLine == "" {
		return
	}
	jobsMu.Lock()
	if j, ok := isoJobs[jobID]; ok {
		j.Message = logLine
		appendJobLog(j, logLine)
		j.UpdatedAt = time.Now().Unix()
	}
	jobsMu.Unlock()
}

func storeJobFailureResult(jobID string, res any) {
	jobsMu.Lock()
	if j, ok := isoJobs[jobID]; ok {
		j.Result = res
	}
	jobsMu.Unlock()
}

// AuthHAClusterHosts authenticates cluster hosts with pcsd using credentials
// kept in memory only (never argv, logs or responses).
// The password is exchanged for a pcsd token only over a TLS connection
// pinned to the administrator-approved certificate (stored, or supplied as
// pcsd_fingerprint), and the token is registered through the local pcsd;
// pcs never receives the password. See ha.HostAuth.
func (h *Handler) AuthHAClusterHosts(w http.ResponseWriter, r *http.Request) {
	if h.refuseIfProxmoxManaged(w, r.Context()) {
		return
	}
	if h.enforceAllowedAction(w, r, ha.ActionAuthHosts) {
		return
	}
	var req ha.HostAuthRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErrCode(w, http.StatusBadRequest, "invalid_body", "the request body is not valid JSON")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	res, err := ha.HostAuth(ctx, h.clusterEnv(), req)
	if err != nil {
		code := errorCode(err, "pcs_host_auth_failed")
		status := http.StatusBadGateway
		switch code {
		case ha.CodeProxmoxManaged:
			status = http.StatusConflict
		case ha.CodeInvalidNodeList, "invalid_node_name", "invalid_node_address", "invalid_username", "password_required", "invalid_password", ha.CodePCSPinInvalid:
			status = http.StatusBadRequest
		case ha.CodePCSPinMissing, ha.CodePCSPinMismatch, ha.CodePCSPinConflict, ha.CodePCSDLocalUnavailable:
			// The administrator must supply or confirm the pcsd identity.
			status = http.StatusConflict
		}
		h.auditHA(r, "ha_cluster.host_auth", "ha", map[string]any{"ok": false, "code": code})
		jsonErrCode(w, status, code, err.Error())
		return
	}

	h.auditHA(r, "ha_cluster.host_auth", "ha", map[string]any{"ok": true, "hosts": res.Hosts})
	jsonResp(w, http.StatusOK, res)
}

type haNodeAddAccepted struct {
	models.DownloadJob
	JobID string `json:"job_id"`
	Host  string `json:"host"`
}

// AddHAClusterNode launches an async node-join job reusing the project job
// tracker (`GET /api/jobs/{id}`): preflights -> auth-state check ->
// `pcs cluster node add <host> --start --enable` -> verify Online.
func (h *Handler) AddHAClusterNode(w http.ResponseWriter, r *http.Request) {
	if h.refuseIfProxmoxManaged(w, r.Context()) {
		return
	}
	var raw ha.NodeJoinRequest
	if err := decodeBody(r, &raw); err != nil {
		jsonErrCode(w, http.StatusBadRequest, "invalid_body", "the request body is not valid JSON")
		return
	}
	req, err := ha.NormalizeNodeJoinRequest(raw)
	if err != nil {
		jsonErrCode(w, http.StatusBadRequest, errorCode(err, "invalid_node_name"), err.Error())
		return
	}

	// Replay before the state gate: while the join is in flight the state
	// machine refuses ActionJoinNode, and a retry that carries the same
	// idempotency key must get the job it already created, not a 409.
	hs := h.haState()
	hs.joinMu.Lock()
	if req.IdempotencyKey != "" && hs.joinIdem != nil {
		if prevID, ok := hs.joinIdem[req.Host+"\x00"+req.IdempotencyKey]; ok {
			if existing, found := getJob(prevID); found && existing.Status != "error" {
				hs.joinMu.Unlock()
				jsonResp(w, http.StatusAccepted, haNodeAddAccepted{
					DownloadJob: existing,
					JobID:       existing.ID,
					Host:        req.Host,
				})
				return
			}
		}
	}
	hs.joinMu.Unlock()

	if h.enforceAllowedAction(w, r, ha.ActionJoinNode) {
		return
	}

	hs.joinMu.Lock()
	if hs.joinRunning.Load() || h.removeOperationRunning() || h.otherClusterOperationRunning() {
		hs.joinMu.Unlock()
		jsonErrCode(w, http.StatusConflict, "cluster_operation_busy", "another cluster setup or node operation is already running")
		return
	}
	hs.joinRunning.Store(true)
	hs.joinMu.Unlock()

	env := h.clusterEnv()
	env.ActiveJobs = func() bool { return h.removeOperationRunning() || h.otherClusterOperationRunning() }
	actor, role, ip := audit.FromRequest(r)
	jobIDCh := make(chan string, 1)

	job := submitJobWithPool(jobOwner(r), "ha_cluster_node_add:"+req.Host, "", func(progress func(pct float64, stage string)) (any, error) {
		jobID := <-jobIDCh
		defer func() {
			_ = ha.ClearTransition(h.dataDir())
			hs.joinMu.Lock()
			hs.joinRunning.Store(false)
			if hs.joinJobID == jobID {
				hs.joinJobID = ""
			}
			hs.joinMu.Unlock()
		}()

		opts := ha.NodeJoinOptions{
			OnProgress: func(pct float64, stage, logLine string, _ ha.NodeJoinStatus) {
				recordJobProgressLog(jobID, stage, logLine, pct, progress)
			},
		}
		if nodeJoinOptsTweak != nil {
			opts = nodeJoinOptsTweak(opts)
		}

		res, jerr := ha.JoinClusterNode(context.Background(), env, req, opts)
		if h.audit != nil {
			d := map[string]any{
				"host":        req.Host,
				"state":       res.State,
				"failed_step": res.FailedStep,
				"idempotent":  res.Idempotent,
				"job":         jobID,
			}
			h.audit.Log(audit.Entry{User: actor, Role: role, IP: ip, Action: "ha_cluster.node_add.finish", Resource: "ha", Detail: d})
		}
		if jerr != nil {
			storeJobFailureResult(jobID, res)
			return res, jerr
		}
		return res, nil
	})

	hs.joinMu.Lock()
	hs.joinJobID = job.ID
	if req.IdempotencyKey != "" {
		if hs.joinIdem == nil {
			hs.joinIdem = make(map[string]string)
		}
		hs.joinIdem[req.Host+"\x00"+req.IdempotencyKey] = job.ID
	}
	hs.joinMu.Unlock()
	_ = ha.SaveTransition(h.dataDir(), ha.ActiveTransition{Kind: "join", JobID: job.ID, Host: req.Host})
	jobIDCh <- job.ID

	h.auditHA(r, "ha_cluster.node_add.start", "ha", map[string]any{"host": req.Host, "address": req.Address, "job": job.ID})
	jsonResp(w, http.StatusAccepted, haNodeAddAccepted{
		DownloadJob: *job,
		JobID:       job.ID,
		Host:        req.Host,
	})
}

// RemoveHAClusterNode launches an async graceful node-removal job reusing the
// project job tracker (`GET /api/jobs/{id}`): enforces Phase 2 allowed_actions
// before enqueueing, validates exact node-name confirmation, runs blocking
// preflights (online, no workloads, DRBD >=2 surviving UpToDate replicas,
// quorum retained, CIB+corosync backup), evacuates if needed, runs
// `pcs cluster node remove <name>`, and verifies target cannot rejoin on its own.
func (h *Handler) RemoveHAClusterNode(w http.ResponseWriter, r *http.Request) {
	if h.refuseIfProxmoxManaged(w, r.Context()) {
		return
	}
	node := chi.URLParam(r, "name")
	var raw ha.NodeRemoveRequest
	if err := decodeBody(r, &raw); err != nil {
		jsonErrCode(w, http.StatusBadRequest, "invalid_body", "the request body is not valid JSON")
		return
	}
	host, req, err := ha.NormalizeNodeRemoveRequest(node, raw)
	if err != nil {
		code := errorCode(err, "invalid_node_name")
		if code == ha.CodeConfirmationRequired {
			h.auditHA(r, "ha_cluster.node_remove.refused", "ha", map[string]any{"host": strings.TrimSpace(node), "reason": code})
		}
		jsonErrCode(w, http.StatusBadRequest, code, err.Error())
		return
	}

	// Derive live state before enqueueing; fail-closed on unknown/degraded.
	cs := h.probeClusterStateForStatus(r.Context())
	if cs.State == ha.ClusterStateUnknown || cs.State == ha.ClusterStateDegraded {
		writeActionNotAllowed(w, cs, ha.ActionRemoveNode)
		return
	}

	hs := h.haState()
	idemKey := host + "\x00" + req.IdempotencyKey
	if req.IdempotencyKey != "" {
		hs.removeMu.Lock()
		prevID := ""
		if hs.removeIdem != nil {
			prevID = hs.removeIdem[idemKey]
		}
		hs.removeMu.Unlock()
		if prevID != "" {
			if existing, found := getJob(prevID); found && existing.Status != "error" {
				if cs.ActionAllowed(ha.ActionRemoveNode) || (cs.State == ha.ClusterStateRemoving && cs.JobID == prevID && existing.Status == "running") {
					jsonResp(w, http.StatusAccepted, haNodeAddAccepted{
						DownloadJob: existing,
						JobID:       existing.ID,
						Host:        host,
					})
					return
				}
			}
		}
	}

	if !cs.ActionAllowed(ha.ActionRemoveNode) {
		writeActionNotAllowed(w, cs, ha.ActionRemoveNode)
		return
	}

	hs.removeMu.Lock()
	if hs.removeRunning.Load() || h.joinOperationRunning() || h.otherClusterOperationRunning() {
		hs.removeMu.Unlock()
		jsonErrCode(w, http.StatusConflict, "cluster_operation_busy", "another cluster setup or node operation is already running")
		return
	}
	hs.removeRunning.Store(true)
	hs.removeMu.Unlock()

	env := h.clusterEnv()
	env.ActiveJobs = func() bool { return h.joinOperationRunning() || h.otherClusterOperationRunning() }
	cpGroup := h.cpGroup()
	actor, role, ip := audit.FromRequest(r)
	jobIDCh := make(chan string, 1)

	job := submitJobWithPool(jobOwner(r), "ha_cluster_node_remove:"+host, "", func(progress func(pct float64, stage string)) (any, error) {
		jobID := <-jobIDCh
		defer func() {
			_ = ha.ClearTransition(h.dataDir())
			hs.removeMu.Lock()
			hs.removeRunning.Store(false)
			if hs.removeJobID == jobID {
				hs.removeJobID = ""
			}
			hs.removeMu.Unlock()
		}()

		opts := ha.NodeRemoveOptions{
			CPGroup: cpGroup,
			OnProgress: func(pct float64, stage, logLine string, _ ha.NodeRemoveStatus) {
				recordJobProgressLog(jobID, stage, logLine, pct, progress)
			},
		}
		if nodeRemoveOptsTweak != nil {
			opts = nodeRemoveOptsTweak(opts)
		}

		res, jerr := ha.RemoveClusterNode(context.Background(), env, host, req, opts)
		if h.audit != nil {
			d := map[string]any{
				"host":        host,
				"state":       res.State,
				"failed_step": res.FailedStep,
				"error_code":  res.ErrorCode,
				"idempotent":  res.Idempotent,
				"job":         jobID,
			}
			h.audit.Log(audit.Entry{User: actor, Role: role, IP: ip, Action: "ha_cluster.node_remove.finish", Resource: "ha", Detail: d})
		}
		if jerr != nil {
			storeJobFailureResult(jobID, res)
			return res, jerr
		}
		return res, nil
	})

	hs.removeMu.Lock()
	hs.removeJobID = job.ID
	if req.IdempotencyKey != "" {
		if hs.removeIdem == nil {
			hs.removeIdem = make(map[string]string)
		}
		hs.removeIdem[idemKey] = job.ID
	}
	hs.removeMu.Unlock()
	_ = ha.SaveTransition(h.dataDir(), ha.ActiveTransition{Kind: "remove", JobID: job.ID, Host: host})
	jobIDCh <- job.ID

	h.auditHA(r, "ha_cluster.node_remove.start", "ha", map[string]any{"host": host, "job": job.ID})
	jsonResp(w, http.StatusAccepted, haNodeAddAccepted{
		DownloadJob: *job,
		JobID:       job.ID,
		Host:        host,
	})
}

func errorCode(err error, fallback string) string {
	type coder interface{ Code() string }
	if c, ok := err.(coder); ok && c.Code() != "" {
		return c.Code()
	}
	return fallback
}

func refusal(w http.ResponseWriter, status int, msg string, blockers []string) {
	jsonResp(w, status, map[string]any{"error": msg, "code": blockers[0], "blockers": blockers})
}

// TestHAFencing really fences a node (power-cycle). Heavily guarded.
// enforceAllowedAction intentionally precedes FenceWith so fail-closed state
// enforcement blocks destructive fencing in degraded/unknown/transition states
// (e.g. quorum_lost, drbd_inconsistent, failed_actions_present) before any
// fence command or device probe can execute.
func (h *Handler) TestHAFencing(w http.ResponseWriter, r *http.Request) {
	if h.refuseIfProxmoxManaged(w, r.Context()) {
		return
	}
	if h.enforceAllowedAction(w, r, ha.ActionFenceTest) {
		return
	}
	var req struct {
		Node              string `json:"node"`
		Confirm           string `json:"confirm"`
		AllowControlPlane bool   `json:"allow_control_plane"`
		// AcknowledgeUnreliable lets a watchdog-only direct fence run on a
		// node without resources. Its result is never recorded as proof.
		AcknowledgeUnreliable bool `json:"acknowledge_unreliable"`
	}
	if err := decodeBody(r, &req); err != nil || !ha.PacemakerNodeRE.MatchString(req.Node) {
		jsonErrCode(w, http.StatusBadRequest, "invalid_node_name", "node must be a Pacemaker node name")
		return
	}
	if req.Confirm != ha.FenceConfirmation(req.Node) {
		h.auditHA(r, "ha_fencing.test.refused", "ha", map[string]any{"node": req.Node, "reason": ha.RefConfirmRequired})
		refusal(w, http.StatusConflict, "type the exact confirmation to fence a node", []string{ha.RefConfirmRequired})
		return
	}
	res, blockers, st := h.haState().fence.FenceWith(r.Context(), sysutil.DefaultRunner, req.Node, req.Confirm,
		ha.FenceOptions{AllowControlPlane: req.AllowControlPlane, AcknowledgeUnreliable: req.AcknowledgeUnreliable, CPGroup: h.cpGroup()})
	if len(blockers) > 0 {
		h.auditHA(r, "ha_fencing.test.refused", "ha", map[string]any{"node": req.Node, "blockers": blockers})
		if containsString(blockers, ha.RefWatchdogOnlyUnreliable) {
			jsonResp(w, http.StatusConflict, map[string]any{
				"error":       "with watchdog-only SBD a direct fence of a live node does not reboot it; simulate a real failure instead",
				"code":        ha.RefWatchdogOnlyUnreliable,
				"blockers":    blockers,
				"mode":        ha.FencingMode(st),
				"explanation": ha.WatchdogOnlyExplanation(st, req.Node, req.AcknowledgeUnreliable),
				"node":        req.Node,
				"simulate":    map[string]any{"node": req.Node, "command": ha.SimulateFailureCommand},
			})
			return
		}
		refusal(w, http.StatusConflict, "the fencing test was refused; nothing was fenced", blockers)
		return
	}
	user, _, _ := audit.FromRequest(r)
	// Only a real device fence is recorded. In watchdog_only mode (reachable
	// only with an acknowledged, resource-free node) Pacemaker merely assumes
	// the node self-fenced, so the result proves nothing.
	if res.OK && ha.FencingMode(st) == ha.FencingModeDevice {
		_ = ha.SaveFencingRecord(h.dataDir(), ha.FencingRecord{TestedAt: res.FencedAt, Node: req.Node, ClusterName: st.ClusterName, By: user})
	}
	h.auditHA(r, "ha_fencing.test", "ha", map[string]any{"node": req.Node, "ok": res.OK, "fenced_at": res.FencedAt.Format(time.RFC3339)})
	jsonResp(w, http.StatusOK, res)
}

func (h *Handler) StandbyHANode(w http.ResponseWriter, r *http.Request)   { h.setStandby(w, r, true) }
func (h *Handler) UnstandbyHANode(w http.ResponseWriter, r *http.Request) { h.setStandby(w, r, false) }

func (h *Handler) setStandby(w http.ResponseWriter, r *http.Request, standby bool) {
	if h.refuseIfProxmoxManaged(w, r.Context()) {
		return
	}
	if h.enforceAllowedAction(w, r, ha.ActionStandbyNode) {
		return
	}
	node := chi.URLParam(r, "name")
	if !ha.PacemakerNodeRE.MatchString(node) {
		jsonErrCode(w, http.StatusBadRequest, "invalid_node_name", "node must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$")
		return
	}
	h.haState().opLock.Lock()
	defer h.haState().opLock.Unlock()
	st := ha.ProbePacemaker(r.Context(), sysutil.DefaultRunner)
	if st.State != ha.StateObserved && st.State != ha.StateBlocked {
		refusal(w, http.StatusConflict, "Pacemaker state is not readable", []string{ha.RefPacemakerDown})
		return
	}
	known := false
	for _, n := range st.NodeNames {
		known = known || n == node
	}
	for _, n := range st.NodeStates {
		known = known || n.Name == node
	}
	if !known {
		jsonErrCode(w, http.StatusNotFound, ha.RefNodeUnknown, "the node is not in the Pacemaker node list")
		return
	}
	verb, state, action := "unstandby", "online", "ha_node.unstandby"
	if standby {
		verb, state, action = "standby", "standby", "ha_node.standby"
		if blockers := ha.StandbyBlockers(st, node); len(blockers) > 0 {
			h.auditHA(r, action+".refused", "ha", map[string]any{"node": node, "blockers": blockers})
			refusal(w, http.StatusConflict, "refusing: the cluster would lose capacity or quorum", blockers)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if _, err := sysutil.DefaultRunner.Run(ctx, "pcs", "node", verb, node); err != nil {
		h.auditHA(r, action, "ha", map[string]any{"node": node, "ok": false})
		jsonErrCode(w, http.StatusBadGateway, "pcs_failed", "pcs node "+verb+" failed")
		return
	}
	h.auditHA(r, action, "ha", map[string]any{"node": node, "ok": true})
	jsonResp(w, http.StatusOK, map[string]any{"ok": true, "node": node, "state": state})
}

// GetHAFencingEvidence reports how fencing is proven in this cluster. Read-only.
func (h *Handler) GetHAFencingEvidence(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	st := ha.ProbePacemaker(ctx, sysutil.DefaultRunner)
	ev := h.fencingEvidence(st)
	events := ev.Events
	if len(events) > ha.MaxFenceEvents {
		events = events[:ha.MaxFenceEvents]
	}
	var testedAt *string
	if ev.Tested && ev.TestedAt != "" {
		testedAt = &ev.TestedAt
	}
	var recordedBy *string
	if ev.RecordedBy != "" {
		recordedBy = &ev.RecordedBy
	}
	jsonResp(w, http.StatusOK, map[string]any{
		"mode":        ev.Mode,
		"tested":      ev.Tested,
		"tested_at":   testedAt,
		"events":      events,
		"recorded_by": recordedBy,
		"simulate":    map[string]any{"command_template": ha.SimulateFailureCommand},
	})
}

package ha

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Blocking preflight and execution error codes for graceful node removal.
const (
	CodeRemoveNodeUnknown     = "node_unknown"
	CodeRemoveNodeOffline     = "node_offline"
	CodeTargetIsLocalNode     = "target_is_local_node"
	CodeTargetHasWorkloads    = "node_has_workloads"
	CodeLastDRBDReplica       = "last_drbd_replica"
	CodeStorageRedundancyRisk = "storage_redundancy_risk"
	CodeEvacuateFailed        = "node_evacuate_failed"
	CodeNodeRemoveFailed      = "node_remove_failed"
	CodeRemoveVerifyFailed    = "node_verify_failed"
	CodeConfirmationRequired  = "confirmation_required"
)

const (
	removeVerifyAttempts = 6
	removeVerifyInterval = 5 * time.Second
)

// NodeRemoveRequest is the body of DELETE /api/modules/ha/cluster/nodes/{name}.
type NodeRemoveRequest struct {
	Confirm        string `json:"confirm"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// NodeRemoveStatus captures the step-by-step state and artifacts of a node remove job.
type NodeRemoveStatus struct {
	Host              string      `json:"host"`
	State             string      `json:"state"`
	Steps             []SetupStep `json:"steps"`
	FailedStep        string      `json:"failed_step,omitempty"`
	Error             string      `json:"error,omitempty"`
	ErrorCode         string      `json:"error_code,omitempty"`
	BackupPath        string      `json:"backup_path,omitempty"`
	Idempotent        bool        `json:"idempotent,omitempty"`
	NodesConfigured   int         `json:"nodes_configured,omitempty"`
	NodesOnline       int         `json:"nodes_online,omitempty"`
	Quorum            *bool       `json:"quorum,omitempty"`
	RejoinGuidance    []string    `json:"rejoin_guidance,omitempty"`
	Log               []string    `json:"log"`
	CommandsRemaining []string    `json:"commands_remaining"`
	UpdatedAt         time.Time   `json:"updated_at"`
}

// NodeRemoveProgressFn receives progress updates during RemoveClusterNode.
type NodeRemoveProgressFn func(pct float64, stage string, logLine string, status NodeRemoveStatus)

// NodeRemoveOptions customizes timing/testing hooks for RemoveClusterNode.
type NodeRemoveOptions struct {
	Now            func() time.Time
	Sleep          func(time.Duration)
	VerifyAttempts int
	VerifyInterval time.Duration
	CPGroup        string
	OnProgress     NodeRemoveProgressFn
}

var nodeRemoveStepOrder = []string{
	"preflight_node_online",
	"preflight_no_workloads",
	"preflight_drbd_redundancy",
	"preflight_quorum_retained",
	"preflight_backup",
	"evacuate_node",
	"node_remove",
	"verify_removed",
}

type removalRecord struct {
	Host        string    `json:"host"`
	ClusterName string    `json:"cluster_name,omitempty"`
	RemovedAt   time.Time `json:"removed_at"`
}

type persistedRemovals struct {
	Removals []removalRecord `json:"removals"`
}

// NormalizeNodeRemoveRequest validates the node name and exact confirmation string.
func NormalizeNodeRemoveRequest(target string, req NodeRemoveRequest) (string, NodeRemoveRequest, error) {
	host := strings.TrimSpace(target)
	if !PacemakerNodeRE.MatchString(host) {
		return "", NodeRemoveRequest{}, newCodedError("invalid_node_name", "node must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$")
	}
	if req.Confirm != host {
		return "", NodeRemoveRequest{}, newCodedError(CodeConfirmationRequired, "confirm must match the exact target node name")
	}
	return host, NodeRemoveRequest{
		Confirm:        req.Confirm,
		IdempotencyKey: strings.TrimSpace(req.IdempotencyKey),
	}, nil
}

// RemoveClusterNode runs the graceful node-removal workflow:
// idempotency check -> blocking preflights (online, no workloads, no last DRBD
// replica / >=2 surviving UpToDate replicas, quorum retained, CIB+corosync backup)
// -> evacuate if anything remains -> `pcs cluster node remove <host>`
// -> verify target cannot rejoin on its own and survivors keep quorum.
//
// Mid-way failures stop immediately, preserve backup/metadata, and emit manual
// CLI guidance without attempting any automatic rollback.
func RemoveClusterNode(ctx context.Context, env ClusterEnv, rawTarget string, rawReq NodeRemoveRequest, opts ...NodeRemoveOptions) (NodeRemoveStatus, error) {
	var opt NodeRemoveOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Sleep == nil {
		opt.Sleep = time.Sleep
	}
	if opt.VerifyAttempts <= 0 {
		opt.VerifyAttempts = removeVerifyAttempts
	}
	if opt.VerifyInterval == 0 {
		opt.VerifyInterval = removeVerifyInterval
	}

	steps := make([]SetupStep, 0, len(nodeRemoveStepOrder))
	for _, id := range nodeRemoveStepOrder {
		steps = append(steps, SetupStep{ID: id, State: StepPending})
	}
	status := NodeRemoveStatus{
		Host:              strings.TrimSpace(rawTarget),
		State:             SetupRunning,
		Steps:             steps,
		Log:               []string{},
		CommandsRemaining: []string{},
		UpdatedAt:         opt.Now().UTC(),
	}

	emit := func(pct float64, stage, line string) {
		if line != "" {
			status.Log = append(status.Log, opt.Now().Format("15:04:05")+" "+line)
			if len(status.Log) > setupLogLimit {
				status.Log = append([]string(nil), status.Log[len(status.Log)-setupLogLimit:]...)
			}
		}
		status.UpdatedAt = opt.Now().UTC()
		if opt.OnProgress != nil {
			opt.OnProgress(pct, stage, line, cloneRemoveStatus(status))
		}
	}
	setStep := func(id, state, detail string) {
		for i := range status.Steps {
			if status.Steps[i].ID == id {
				status.Steps[i].State = state
				status.Steps[i].Detail = detail
				break
			}
		}
	}
	failStep := func(step, code, msg string, pct float64, remaining []string) (NodeRemoveStatus, error) {
		setStep(step, StepFailed, msg)
		status.State = SetupFailed
		status.FailedStep = step
		status.ErrorCode = code
		status.Error = msg
		if remaining != nil {
			status.CommandsRemaining = remaining
		}
		emit(pct, step, fmt.Sprintf("FAILED %s (%s): %s", step, code, msg))
		return cloneRemoveStatus(status), newCodedError(code, msg)
	}

	if pve, err := env.PVEManaged(ctx); err != nil || pve {
		return failStep(nodeRemoveStepOrder[0], CodeProxmoxManaged, ProxmoxManagedMessage, 5, nil)
	}
	host, req, err := NormalizeNodeRemoveRequest(rawTarget, rawReq)
	if err != nil {
		return failStep(nodeRemoveStepOrder[0], codedErrorCode(err, "invalid_node_name"), err.Error(), 5, nil)
	}
	status.Host = host
	_ = req

	st := ProbePacemaker(ctx, env.Runner)
	coroNodes, _, coroErr := readCorosyncNodes(env.CorosyncConf)

	// Idempotent retry: if WebKVM already removed this node and the surviving
	// cluster is healthy with quorum, return success without mutating anything.
	if isIdempotentRemoval(env, host, st, coroNodes, coroErr) {
		for i := range status.Steps {
			status.Steps[i].State = StepSkipped
			status.Steps[i].Detail = "already removed from cluster"
		}
		status.State = SetupDone
		status.Idempotent = true
		status.NodesConfigured = st.NodesConfigured
		status.NodesOnline = st.NodesOnline
		status.Quorum = st.Quorum
		status.RejoinGuidance = rejoinGuidanceFor(host)
		emit(100, "done", fmt.Sprintf("node %s is already removed from cluster %s (idempotent no-op)", host, st.ClusterName))
		return cloneRemoveStatus(status), nil
	}

	// Preflight 1: target node exists and is ONLINE; no other HA jobs active.
	setStep("preflight_node_online", StepRunning, "")
	emit(10, "preflight_node_online", "checking cluster health and that "+host+" is online")
	if AnyOperationRunning() || (env.ActiveJobs != nil && env.ActiveJobs()) {
		return failStep("preflight_node_online", CodeClusterUnhealthy, "another cluster operation or HA job is currently in progress", 10, nil)
	}
	if coroErr != nil {
		return failStep("preflight_node_online", CodeClusterUnhealthy, "cannot read corosync.conf: "+coroErr.Error(), 10, nil)
	}
	if st.State != StateObserved || st.Quorum == nil || !*st.Quorum {
		return failStep("preflight_node_online", CodeClusterUnhealthy, "cluster is not healthy or lacks quorum", 10, nil)
	}
	if env.Hostname != nil {
		if localHost, herr := env.Hostname(); herr == nil && sameHostName(localHost, host) {
			return failStep("preflight_node_online", CodeTargetIsLocalNode, "cannot remove the local node serving this WebKVM panel", 10, nil)
		}
	}
	targetNode, foundInPM := findPacemakerNode(st, host)
	targetAddr := findCorosyncNodeAddr(coroNodes, host)
	if !foundInPM && targetAddr == "" {
		return failStep("preflight_node_online", CodeRemoveNodeUnknown, fmt.Sprintf("node %s is not a member of the cluster", host), 10, nil)
	}
	if !foundInPM || !targetNode.Online || targetNode.Unclean {
		return failStep("preflight_node_online", CodeRemoveNodeOffline, fmt.Sprintf("target node %s must be online and clean before removal", host), 10, nil)
	}
	setStep("preflight_node_online", StepDone, targetNode.Name+" is online")

	// Preflight 2: target hosts no workloads or control-plane resources.
	setStep("preflight_no_workloads", StepRunning, "")
	emit(22, "preflight_no_workloads", "verifying "+host+" hosts no active workloads")
	cibBytes, cibErr := env.run(ctx, 15*time.Second, "pcs", "cluster", "cib")
	if cibErr != nil || len(strings.TrimSpace(string(cibBytes))) == 0 {
		return failStep("preflight_no_workloads", CodeClusterUnhealthy, "cannot read Pacemaker CIB configuration", 22, nil)
	}
	// A DRBD copy that nobody uses is not a workload: the next check decides
	// whether it can go, and evacuate_node stops it.
	busy := st
	busy.Resources = slices.DeleteFunc(slices.Clone(st.Resources), func(r PacemakerResource) bool {
		return r.Agent == "ocf:linbit:drbd" && (r.Role == "Unpromoted" || r.Role == "Slave")
	})
	if rsc := activeResourceOnNode(busy, host); rsc != "" {
		return failStep("preflight_no_workloads", CodeTargetHasWorkloads, fmt.Sprintf("target node %s still hosts active resource %s; move or disable it first", host, rsc), 22,
			[]string{"sudo pcs resource move " + rsc, "sudo pcs status"})
	}
	if workloads, werr := ParseWorkloads(cibBytes, nil, opt.CPGroup); werr == nil {
		for _, wl := range workloads {
			if len(wl.AllowedNodes) == 1 && sameHostName(wl.AllowedNodes[0], host) {
				return failStep("preflight_no_workloads", CodeTargetHasWorkloads, fmt.Sprintf("workload %s is pinned exclusively to %s", wl.Key, host), 22, nil)
			}
		}
	}
	setStep("preflight_no_workloads", StepDone, "no workloads hosted on "+host)

	// Preflight 3: DRBD last-replica and >=2 surviving UpToDate redundancy check.
	setStep("preflight_drbd_redundancy", StepRunning, "")
	emit(34, "preflight_drbd_redundancy", "checking DRBD replica redundancy for "+host)
	drbdDetail, drbdCode, drbdErr := checkDRBDRemovalSafety(ctx, env, host, cibBytes)
	if drbdErr != nil {
		return failStep("preflight_drbd_redundancy", drbdCode, drbdErr.Error(), 34, nil)
	}
	setStep("preflight_drbd_redundancy", StepDone, drbdDetail)

	// Preflight 4: survivors retain quorum (and SBD auto_tie_breaker for 3->2).
	setStep("preflight_quorum_retained", StepRunning, "")
	emit(46, "preflight_quorum_retained", "checking surviving cluster quorum after removing "+host)
	quorumDetail, qErr := checkSurvivingQuorum(env, st, coroNodes, host)
	if qErr != nil {
		return failStep("preflight_quorum_retained", codedErrorCode(qErr, RefWouldLoseQuorum), qErr.Error(), 46, nil)
	}
	setStep("preflight_quorum_retained", StepDone, quorumDetail)

	// Step 5 (Backup): capture CIB + corosync.conf before any cluster mutation.
	setStep("preflight_backup", StepRunning, "")
	emit(58, "preflight_backup", "capturing CIB and corosync.conf backup")
	backupPath, err := captureClusterBackupForOp(ctx, env, "node_remove", "pre-remove", host, st.ClusterName, opt.Now())
	if err != nil {
		return failStep("preflight_backup", CodeConfigBackupFailed, err.Error(), 58, nil)
	}
	status.BackupPath = backupPath
	setStep("preflight_backup", StepDone, backupPath)

	// Step 6 (Evacuate if anything appeared between preflight and backup).
	setStep("evacuate_node", StepRunning, "")
	emit(70, "evacuate_node", "verifying target node is evacuated before removal")
	cur := ProbePacemaker(ctx, env.Runner)
	putInStandby := false
	if rsc := activeResourceOnNode(cur, host); rsc != "" {
		// KNOWN EXCEPTION (documented in docs/HA-RELEASE-NOTES-DRAFT.md, review
		// before the next release): evacuation uses `pcs node standby`, so
		// Pacemaker picks the destination of each resource itself. This path does
		// NOT go through the pcsd identity guard in MoveHAWorkload/MoveWorkload.
		// Council consensus: document now, route through the guard later, with tests.
		emit(72, "evacuate_node", "$ pcs node standby "+host)
		if out, serr := env.run(ctx, 30*time.Second, "pcs", "node", "standby", host); serr != nil {
			detail := fmt.Sprintf("failed to evacuate %s (resource %s): %v", host, rsc, serr)
			if t := tail(out); t != "" {
				detail += ": " + t
			}
			return failStep("evacuate_node", CodeEvacuateFailed, detail, 72, []string{
				"sudo pcs node standby " + host,
				"sudo pcs status",
			})
		}
		putInStandby = true
		evacuated := false
		for attempt := 0; attempt < opt.VerifyAttempts; attempt++ {
			if attempt > 0 {
				opt.Sleep(opt.VerifyInterval)
			}
			cur = ProbePacemaker(ctx, env.Runner)
			if activeResourceOnNode(cur, host) == "" {
				evacuated = true
				break
			}
		}
		if !evacuated {
			return failStep("evacuate_node", CodeEvacuateFailed, fmt.Sprintf("resource %s remained active on %s after standby", rsc, host), 74, []string{
				"sudo pcs resource move " + rsc,
				"sudo pcs status",
			})
		}
		setStep("evacuate_node", StepDone, "evacuated "+rsc+" from "+host)
	} else {
		setStep("evacuate_node", StepDone, "target clear, no evacuation needed")
	}

	// Step 7 (Remove): resumable `pcs cluster node remove <host>`.
	setStep("node_remove", StepRunning, "")
	curCoro, _, curCoroErr := readCorosyncNodes(env.CorosyncConf)
	alreadyGoneFromPM := !nodeInPacemaker(cur, host)
	alreadyGoneFromCoro := curCoroErr == nil && findCorosyncNodeAddr(curCoro, host) == ""
	if alreadyGoneFromPM && alreadyGoneFromCoro {
		emit(84, "node_remove", host+" is already absent from Pacemaker and corosync.conf (resuming verification)")
		setStep("node_remove", StepSkipped, "already removed from cluster membership")
	} else {
		removeArgs := []string{"cluster", "node", "remove", host}
		emit(82, "node_remove", "$ pcs "+strings.Join(removeArgs, " "))
		if out, rerr := env.run(ctx, 3*time.Minute, "pcs", removeArgs...); rerr != nil {
			detail := fmt.Sprintf("pcs cluster node remove failed: %v", rerr)
			if t := tail(out); t != "" {
				detail = fmt.Sprintf("pcs cluster node remove failed: %v: %s", rerr, t)
			}
			if putInStandby {
				detail += ". If abandoning removal and the node is still a member, run sudo pcs node unstandby " + host
			}
			return failStep("node_remove", CodeNodeRemoveFailed, detail, 82, []string{
				"sudo pcs status",
				"sudo pcs cluster node remove " + host,
				"sudo pcs cluster stop " + host,
			})
		}
		setStep("node_remove", StepDone, "removed "+host+" from cluster")
	}

	// Step 8 (Verify): target cannot rejoin on its own and survivors keep quorum.
	setStep("verify_removed", StepRunning, "")
	emit(92, "verify_removed", "verifying "+host+" is removed, cannot auto-rejoin, and survivors retain quorum")
	verified := false
	var verifyDetail string
	var finalPM PacemakerStatus
	for attempt := 0; attempt < opt.VerifyAttempts; attempt++ {
		if attempt > 0 {
			opt.Sleep(opt.VerifyInterval)
		}
		finalPM = ProbePacemaker(ctx, env.Runner)
		postCoro, _, postCoroErr := readCorosyncNodes(env.CorosyncConf)
		ok, reason := verifyNodeRemoved(finalPM, postCoro, postCoroErr, host)
		if ok {
			verified = true
			verifyDetail = reason
			break
		}
		verifyDetail = reason
	}
	if !verified {
		return failStep("verify_removed", CodeRemoveVerifyFailed, verifyDetail, 92, []string{
			"sudo pcs status",
			"sudo pcs cluster node remove " + host,
		})
	}

	// Verify target cannot rejoin on its own (clean corosync.conf/CIB & stopped services).
	if targetNote, verr := verifyTargetCannotRejoin(ctx, env, host, targetAddr); verr != nil {
		return failStep("verify_removed", CodeRemoveVerifyFailed, verr.Error(), 95, []string{
			"ssh " + host + " 'sudo systemctl stop pacemaker corosync sbd'",
			"sudo pcs status",
		})
	} else if targetNote != "" {
		verifyDetail += "; " + targetNote
	}
	setStep("verify_removed", StepDone, verifyDetail)

	_ = clearJoinRecord(env.DataDir, host)
	if err := recordSuccessfulRemoval(env.DataDir, removalRecord{
		Host:        host,
		ClusterName: finalPM.ClusterName,
		RemovedAt:   opt.Now().UTC(),
	}); err != nil {
		emit(98, "verify_removed", "warning: could not persist removal record: "+err.Error())
	}

	status.State = SetupDone
	status.NodesConfigured = finalPM.NodesConfigured
	status.NodesOnline = finalPM.NodesOnline
	status.Quorum = finalPM.Quorum
	status.RejoinGuidance = rejoinGuidanceFor(host)
	emit(100, "done", fmt.Sprintf("node %s removed cleanly: %s", host, verifyDetail))
	return cloneRemoveStatus(status), nil
}

func findPacemakerNode(st PacemakerStatus, host string) (PacemakerNode, bool) {
	for _, n := range st.NodeStates {
		if sameHostName(n.Name, host) {
			return n, true
		}
	}
	for _, name := range st.NodeNames {
		if sameHostName(name, host) {
			return PacemakerNode{Name: name}, true
		}
	}
	return PacemakerNode{}, false
}

func nodeInPacemaker(st PacemakerStatus, host string) bool {
	_, ok := findPacemakerNode(st, host)
	return ok
}

func findCorosyncNodeAddr(coroNodes []corosyncNodeEntry, host string) string {
	for _, n := range coroNodes {
		if sameHostName(n.Name, host) {
			if strings.TrimSpace(n.Addr) != "" {
				return strings.TrimSpace(n.Addr)
			}
			return n.Name
		}
	}
	return ""
}

func activeResourceOnNode(st PacemakerStatus, host string) string {
	for _, r := range st.Resources {
		if r.Active && r.Node != "" && sameHostName(r.Node, host) {
			return r.ID
		}
	}
	return ""
}

func checkDRBDRemovalSafety(ctx context.Context, env ClusterEnv, target string, cibBytes []byte) (string, string, error) {
	cibDRBD := cibDRBDResources(cibBytes)
	out, err := env.run(ctx, 10*time.Second, "drbdsetup", "status", "--verbose")
	if err != nil {
		if len(cibDRBD) > 0 {
			return "", CodeStorageRedundancyRisk, fmt.Errorf("cannot verify DRBD replica redundancy while CIB references DRBD resources: %v", err)
		}
		var execErr *exec.Error
		if errors.As(err, &execErr) || len(strings.TrimSpace(string(out))) == 0 {
			return "no DRBD resources configured", "", nil
		}
		return "", CodeStorageRedundancyRisk, fmt.Errorf("drbdsetup status failed: %v", err)
	}
	text := strings.TrimSpace(string(out))
	if text == "" {
		if len(cibDRBD) > 0 {
			return "", CodeStorageRedundancyRisk, errors.New("drbdsetup reported no resources while CIB references DRBD resources")
		}
		return "no DRBD resources active", "", nil
	}

	localHost := ""
	if env.Hostname != nil {
		localHost, _ = env.Hostname()
	}

	resources := parseDRBDStatus(nameDRBDPeers(ctx, env.Runner, text, localHost))
	for want := range cibDRBD {
		if !slices.ContainsFunc(resources, func(r *drbdResource) bool { return r.name == want }) {
			return "", CodeStorageRedundancyRisk, fmt.Errorf("DRBD resource %s has no copy on this node, so its copies cannot be checked: remove %s from the panel of a node that has one", want, target)
		}
	}
	checked := 0
	for _, res := range resources {
		for _, p := range res.peers {
			if p.name == anonymousPeer {
				return "", CodeStorageRedundancyRisk, fmt.Errorf("cannot tell which node has the other copy of DRBD resource %s", res.name)
			}
		}
		targetIsReplica := sameHostName(localHost, target)
		if !targetIsReplica {
			for _, p := range res.peers {
				if sameHostName(p.name, target) {
					targetIsReplica = true
					break
				}
			}
		}
		if !targetIsReplica {
			continue
		}
		checked++
		survivingUpToDate := 0
		if !sameHostName(localHost, target) && res.disk == "UpToDate" {
			survivingUpToDate++
		}
		for _, p := range res.peers {
			if !sameHostName(p.name, target) && p.disk == "UpToDate" {
				survivingUpToDate++
			}
		}
		if survivingUpToDate == 0 {
			return "", CodeLastDRBDReplica, fmt.Errorf("target node %s holds the last UpToDate DRBD replica for resource %s", target, res.name)
		}
		if survivingUpToDate < 2 {
			return "", CodeStorageRedundancyRisk, fmt.Errorf("removing %s would leave only %d surviving UpToDate replica(s) for DRBD resource %s (require >=2)", target, survivingUpToDate, res.name)
		}
	}
	if checked == 0 {
		return "target hosts no DRBD replicas", "", nil
	}
	return fmt.Sprintf("verified >=2 surviving UpToDate replicas across %d DRBD resource(s)", checked), "", nil
}

func checkSurvivingQuorum(env ClusterEnv, st PacemakerStatus, coroNodes []corosyncNodeEntry, target string) (string, error) {
	survivingConfigured := 0
	survivingOnline := 0
	if len(st.NodeStates) > 0 {
		for _, n := range st.NodeStates {
			if sameHostName(n.Name, target) {
				continue
			}
			survivingConfigured++
			if n.Online && !n.Unclean {
				survivingOnline++
			}
		}
	} else {
		for _, n := range coroNodes {
			if !sameHostName(n.Name, target) {
				survivingConfigured++
			}
		}
		if survivingConfigured == 0 && st.NodesConfigured > 1 {
			survivingConfigured = st.NodesConfigured - 1
		}
		if st.NodesOnline > 1 {
			survivingOnline = st.NodesOnline - 1
		}
	}

	if survivingConfigured < 2 {
		return "", newCodedError(RefWouldLoseQuorum, "cannot remove node: at least 2 configured nodes must remain in the cluster")
	}
	needed := survivingConfigured/2 + 1
	if survivingOnline < needed {
		return "", newCodedError(RefWouldLoseQuorum, fmt.Sprintf("removing %s would leave %d of %d surviving nodes online (need %d for quorum)", target, survivingOnline, survivingConfigured, needed))
	}
	if survivingConfigured == 2 && st.WatchdogFencing != nil && *st.WatchdogFencing {
		atb, err := corosyncHasAutoTieBreaker(env.CorosyncConf)
		if err != nil {
			return "", newCodedError(RefWouldLoseQuorum, "cannot verify corosync auto_tie_breaker for 2-node SBD quorum: "+err.Error())
		}
		if !atb {
			return "", newCodedError(RefWouldLoseQuorum, "SBD fencing requires corosync auto_tie_breaker=1 before reducing from 3 to 2 nodes")
		}
	}
	return fmt.Sprintf("survivors retain quorum (%d/%d online, need %d)", survivingOnline, survivingConfigured, needed), nil
}

func corosyncHasAutoTieBreaker(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if strings.HasPrefix(line, "auto_tie_breaker:") {
			val := strings.TrimSpace(strings.TrimPrefix(line, "auto_tie_breaker:"))
			return val == "1" || strings.EqualFold(val, "on") || strings.EqualFold(val, "yes"), nil
		}
	}
	return false, nil
}

func verifyNodeRemoved(st PacemakerStatus, coroNodes []corosyncNodeEntry, coroErr error, target string) (bool, string) {
	if st.State != StateObserved {
		return false, "pacemaker state is " + st.State
	}
	if st.Quorum == nil || !*st.Quorum {
		return false, "surviving cluster lost quorum"
	}
	if nodeInPacemaker(st, target) {
		return false, fmt.Sprintf("node %s is still present in Pacemaker status", target)
	}
	if coroErr != nil {
		return false, "cannot read corosync.conf: " + coroErr.Error()
	}
	if findCorosyncNodeAddr(coroNodes, target) != "" {
		return false, fmt.Sprintf("node %s is still listed in corosync.conf", target)
	}
	if st.NodesOnline < 2 || st.NodesOnline < st.NodesConfigured {
		return false, fmt.Sprintf("only %d/%d surviving nodes online", st.NodesOnline, st.NodesConfigured)
	}
	return true, fmt.Sprintf("%d/%d surviving nodes online, quorum ok", st.NodesOnline, st.NodesConfigured)
}

func verifyTargetCannotRejoin(ctx context.Context, env ClusterEnv, target, targetAddr string) (string, error) {
	if env.ProbeJoiner == nil && (env.PcsKnownHosts == "" || env.Runner == nil) {
		return "", nil
	}
	probeIP := targetAddr
	if env.LookupHost != nil {
		if ips, err := env.LookupHost(ctx, target); err == nil && len(ips) > 0 {
			probeIP = ips[0]
		}
	}
	if probeIP == "" {
		probeIP = target
	}
	info, err := probeJoinerNode(ctx, env, target, probeIP)
	if err != nil {
		code := codedErrorCode(err, "")
		if code == CodeHostAuthMissing || code == CodeHostAuthUnknown || code == CodePCSPinMissing {
			// The node is already out of the cluster: a missing pin means the
			// probe cannot run, not that the removal failed. Never fail the job
			// after the irreversible step for a verification limitation.
			return "target not trusted in pcsd known-hosts (could not verify)", nil
		}
		return "", fmt.Errorf("could not verify target node %s is stopped/clean: %w", target, err)
	}
	if info.HasCorosyncConf || info.HasCIB || info.ClusterActive {
		return "", fmt.Errorf("target node %s still has cluster config or active cluster services and could attempt to rejoin", target)
	}
	return "target clean (no corosync.conf/CIB, cluster services stopped)", nil
}

func rejoinGuidanceFor(host string) []string {
	return []string{
		"Use \"Add a node\" in WebKVM (Nodes -> Cluster & HA) or run on a healthy cluster node:",
		"sudo pcs host auth -u hacluster " + host,
		"sudo pcs cluster node add " + host + " --start --enable",
	}
}

func cloneRemoveStatus(s NodeRemoveStatus) NodeRemoveStatus {
	s.Steps = append([]SetupStep{}, s.Steps...)
	s.RejoinGuidance = append([]string{}, s.RejoinGuidance...)
	s.Log = append([]string{}, s.Log...)
	s.CommandsRemaining = append([]string{}, s.CommandsRemaining...)
	return s
}

func removalsPath(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	return filepath.Join(strings.TrimSpace(dataDir), "ha-cluster-removals.json")
}

func loadRemovals(dataDir string) persistedRemovals {
	p := removalsPath(dataDir)
	if p == "" {
		return persistedRemovals{}
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return persistedRemovals{}
	}
	var out persistedRemovals
	if json.Unmarshal(data, &out) != nil {
		return persistedRemovals{}
	}
	return out
}

func recordSuccessfulRemoval(dataDir string, rec removalRecord) error {
	p := removalsPath(dataDir)
	if p == "" {
		return nil
	}
	cur := loadRemovals(dataDir)
	next := make([]removalRecord, 0, len(cur.Removals)+1)
	replaced := false
	for _, existing := range cur.Removals {
		if sameHostName(existing.Host, rec.Host) {
			next = append(next, rec)
			replaced = true
		} else {
			next = append(next, existing)
		}
	}
	if !replaced {
		next = append(next, rec)
	}
	data, err := json.MarshalIndent(persistedRemovals{Removals: next}, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(p, data, 0o600)
}

func clearRemovalRecord(dataDir, host string) error {
	p := removalsPath(dataDir)
	if p == "" {
		return nil
	}
	cur := loadRemovals(dataDir)
	if len(cur.Removals) == 0 {
		return nil
	}
	next := make([]removalRecord, 0, len(cur.Removals))
	changed := false
	for _, existing := range cur.Removals {
		if sameHostName(existing.Host, host) {
			changed = true
			continue
		}
		next = append(next, existing)
	}
	if !changed {
		return nil
	}
	data, err := json.MarshalIndent(persistedRemovals{Removals: next}, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(p, data, 0o600)
}

func isIdempotentRemoval(env ClusterEnv, host string, st PacemakerStatus, coroNodes []corosyncNodeEntry, coroErr error) bool {
	if st.State != StateObserved || st.Quorum == nil || !*st.Quorum || coroErr != nil {
		return false
	}
	if nodeInPacemaker(st, host) || findCorosyncNodeAddr(coroNodes, host) != "" {
		return false
	}
	for _, rec := range loadRemovals(env.DataDir).Removals {
		if !sameHostName(rec.Host, host) {
			continue
		}
		if rec.ClusterName != "" && st.ClusterName != "" && rec.ClusterName != st.ClusterName {
			continue
		}
		return true
	}
	return false
}

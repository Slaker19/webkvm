package ha

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Server-derived cluster lifecycle states (never persisted as an FSM).
const (
	ClusterStateAbsent   = "absent"
	ClusterStateForming  = "forming"
	ClusterStateFormed   = "formed"
	ClusterStateDegraded = "degraded"
	ClusterStateRemoving = "removing"
	ClusterStateUnknown  = "unknown"
)

// Finite set of cluster actions enforced on the server and consumed by the UI.
const (
	ActionFormCluster     = "form_cluster"
	ActionAuthHosts       = "auth_hosts"
	ActionJoinNode        = "join_node"
	ActionRemoveNode      = "remove_node"
	ActionStandbyNode     = "standby_node"
	ActionFenceTest       = "fence_test"
	ActionViewDiagnostics = "view_diagnostics"
	ActionViewJob         = "view_job"
)

// DefaultClusterProbeStaleAfter bounds how old <last_update> from crm_mon may be
// before the observation is treated as stale (unknown / fail-closed).
const DefaultClusterProbeStaleAfter = 5 * time.Minute

// ClusterStateReason explains why the cluster is in its derived state or why
// actions are restricted.
type ClusterStateReason struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// ClusterStateView is the authoritative state object derived on every request
// from live probes and active/interrupted transition records.
type ClusterStateView struct {
	State           string               `json:"state"`
	Reasons         []ClusterStateReason `json:"reasons"`
	AllowedActions  []string             `json:"allowed_actions"`
	JobID           string               `json:"job_id,omitempty"`
	ObservedAt      time.Time            `json:"observed_at"`
	ClusterName     string               `json:"cluster_name,omitempty"`
	NodesConfigured int                  `json:"nodes_configured"`
	NodesOnline     int                  `json:"nodes_online"`
	NodeNames       []string             `json:"node_names"`
	Quorum          *bool                `json:"quorum,omitempty"`
	// PCSDPins reports whether each known node has a pinned pcsd certificate.
	// Filled by the API layer (it needs the data dir), never by the pure state
	// derivation.
	PCSDPins map[string]bool `json:"pcsd_pins,omitempty"`
	// PCSDIdentity classifies each node: approved, legacy (re-approval required)
	// or missing. Membership changes are refused while any node is not approved.
	PCSDIdentity map[string]string `json:"pcsd_identity,omitempty"`
}

// ActionAllowed reports whether action is permitted by this derived state.
func (v ClusterStateView) ActionAllowed(action string) bool {
	for _, a := range v.AllowedActions {
		if a == action {
			return true
		}
	}
	return false
}

// HasReason reports whether a reason with code is present.
func (v ClusterStateView) HasReason(code string) bool {
	for _, r := range v.Reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}

// ActiveTransition represents an in-flight or crashed cluster lifecycle job.
type ActiveTransition struct {
	Kind        string    `json:"kind"` // "setup" | "join" | "remove"
	JobID       string    `json:"job_id"`
	Host        string    `json:"host,omitempty"`
	StartedAt   time.Time `json:"started_at,omitempty"`
	PID         int       `json:"pid,omitempty"`
	Interrupted bool      `json:"interrupted,omitempty"`
}

// ArtifactStatus reflects local Corosync/Pacemaker config presence on disk.
type ArtifactStatus struct {
	CorosyncConfPresent bool
	CorosyncConfErr     bool
	CIBPresent          bool
	CIBErr              bool
}

// ServiceUnitsStatus reflects systemd unit states for corosync and pacemaker.
type ServiceUnitsStatus struct {
	Corosync     string
	Pacemaker    string
	CorosyncErr  bool
	PacemakerErr bool
}

// ClusterObservations holds all fresh observations fed into DeriveClusterState.
type ClusterObservations struct {
	Now             time.Time
	StaleAfter      time.Duration
	Transition      *ActiveTransition
	Artifacts       ArtifactStatus
	Services        ServiceUnitsStatus
	Pacemaker       PacemakerStatus
	PacemakerProbed bool
	DRBD            DRBDHealth
	DRBDProbed      bool
	DRBDInUseRes    map[string]bool
}

// ClusterStateProbeOptions lets callers reuse already-captured probes or inject
// transitions and clocks without duplicating external commands.
type ClusterStateProbeOptions struct {
	Now           time.Time
	StaleAfter    time.Duration
	Transition    *ActiveTransition
	Pacemaker     *PacemakerStatus
	DRBD          *DRBDHealth
	DRBDProbed    bool
	SkipDRBDProbe bool
}

func allowedActionsForState(state string) []string {
	switch state {
	case ClusterStateAbsent:
		return []string{ActionFormCluster, ActionAuthHosts, ActionViewDiagnostics}
	case ClusterStateForming, ClusterStateRemoving:
		return []string{ActionViewDiagnostics, ActionViewJob}
	case ClusterStateFormed:
		return []string{ActionAuthHosts, ActionJoinNode, ActionRemoveNode, ActionStandbyNode, ActionFenceTest, ActionViewDiagnostics}
	case ClusterStateDegraded, ClusterStateUnknown:
		return []string{ActionViewDiagnostics}
	default:
		return []string{ActionViewDiagnostics}
	}
}

func newStateView(state string, now time.Time, reasons []ClusterStateReason, pm PacemakerStatus, jobID string) ClusterStateView {
	if reasons == nil {
		reasons = []ClusterStateReason{}
	}
	nodeNames := append([]string{}, pm.NodeNames...)
	if nodeNames == nil {
		nodeNames = []string{}
	}
	return ClusterStateView{
		State:           state,
		Reasons:         reasons,
		AllowedActions:  allowedActionsForState(state),
		JobID:           jobID,
		ObservedAt:      now.UTC(),
		ClusterName:     pm.ClusterName,
		NodesConfigured: pm.NodesConfigured,
		NodesOnline:     pm.NodesOnline,
		NodeNames:       nodeNames,
		Quorum:          pm.Quorum,
	}
}

// DeriveClusterState computes the cluster lifecycle state purely from current
// observations and active transition state. It is deterministic, side-effect
// free, and fail-closed on unreachable or ambiguous probes.
func DeriveClusterState(obs ClusterObservations) ClusterStateView {
	now := obs.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// 1. Active in-flight transition takes precedence while running.
	if obs.Transition != nil && !obs.Transition.Interrupted {
		switch obs.Transition.Kind {
		case "remove":
			return newStateView(ClusterStateRemoving, now, []ClusterStateReason{{
				Code: "remove_job_running",
				Text: "a node removal transition is currently in progress",
			}}, obs.Pacemaker, obs.Transition.JobID)
		case "setup":
			return newStateView(ClusterStateForming, now, []ClusterStateReason{{
				Code: "setup_job_running",
				Text: "a cluster formation job is currently in progress",
			}}, obs.Pacemaker, obs.Transition.JobID)
		case "join":
			return newStateView(ClusterStateForming, now, []ClusterStateReason{{
				Code: "join_job_running",
				Text: "a node join job is currently in progress",
			}}, obs.Pacemaker, obs.Transition.JobID)
		}
	}

	// 2. Fail-closed unknown checks: unreadable artifacts, service probes, or pcs.
	var unknownReasons []ClusterStateReason
	if obs.Artifacts.CorosyncConfErr || obs.Artifacts.CIBErr {
		unknownReasons = append(unknownReasons, ClusterStateReason{
			Code: "artifact_check_failed",
			Text: "cannot read corosync.conf or Pacemaker CIB state on disk",
		})
	}
	if obs.Services.CorosyncErr || obs.Services.PacemakerErr {
		unknownReasons = append(unknownReasons, ClusterStateReason{
			Code: "service_state_unknown",
			Text: "cannot read corosync or pacemaker systemd service state",
		})
	}
	if !obs.PacemakerProbed {
		unknownReasons = append(unknownReasons, ClusterStateReason{
			Code: "probe_unavailable",
			Text: "Pacemaker status probe could not be executed",
		})
	}
	if len(unknownReasons) > 0 {
		return newStateView(ClusterStateUnknown, now, unknownReasons, obs.Pacemaker, "")
	}

	pm := obs.Pacemaker
	switch pm.State {
	case StateNotInstalled, StateError:
		return newStateView(ClusterStateUnknown, now, []ClusterStateReason{{
			Code: "pcs_unreachable",
			Text: "pcs/Pacemaker status is unreachable or unreadable",
		}}, pm, "")
	case StateObserved, StateBlocked:
		if containsStr(pm.Blockers, "pacemaker_config_unavailable") {
			return newStateView(ClusterStateUnknown, now, []ClusterStateReason{{
				Code: "cib_unreachable",
				Text: "Pacemaker CIB configuration could not be read",
			}}, pm, "")
		}
		if pm.Quorum == nil || containsStr(pm.Blockers, "pacemaker_quorum_unknown") {
			return newStateView(ClusterStateUnknown, now, []ClusterStateReason{{
				Code: "quorum_unknown",
				Text: "Pacemaker quorum status could not be determined",
			}}, pm, "")
		}
		if obs.StaleAfter > 0 && pm.LastUpdate != "" {
			if updated, ok := parseCRMMonTime(pm.LastUpdate); ok && now.Sub(updated) > obs.StaleAfter {
				return newStateView(ClusterStateUnknown, now, []ClusterStateReason{{
					Code: "probe_stale",
					Text: fmt.Sprintf("Pacemaker status observation is stale (%s)", pm.LastUpdate),
				}}, pm, "")
			}
		}
	}

	coroStopped := isUnitStopped(obs.Services.Corosync)
	pmStopped := isUnitStopped(obs.Services.Pacemaker)
	coroFailed := obs.Services.Corosync == "failed"
	pmFailed := obs.Services.Pacemaker == "failed"

	// 3. Definitively absent: no corosync.conf, no CIB, services stopped (not failed),
	//    and pcs explicitly reports not configured.
	if !obs.Artifacts.CorosyncConfPresent && !obs.Artifacts.CIBPresent &&
		coroStopped && pmStopped && !coroFailed && !pmFailed &&
		pm.State == StateNotConfigured {
		return newStateView(ClusterStateAbsent, now, []ClusterStateReason{}, pm, "")
	}

	// 4. Not connected in pcs while artifacts or active/failed services exist => degraded.
	if pm.State == StateNotConfigured {
		reasons := []ClusterStateReason{{
			Code: "partial_cluster_config",
			Text: "cluster configuration or services are present, but Pacemaker is not connected",
		}}
		if coroFailed || pmFailed {
			reasons = append(reasons, ClusterStateReason{
				Code: "service_failed",
				Text: "corosync or pacemaker systemd service is in failed state",
			})
		}
		if obs.Transition != nil && obs.Transition.Interrupted {
			reasons = append(reasons, interruptedReason(obs.Transition))
		}
		return newStateView(ClusterStateDegraded, now, reasons, pm, "")
	}

	// 5. Observed / Blocked cluster: check for contradiction if no artifacts & services stopped.
	if !obs.Artifacts.CorosyncConfPresent && !obs.Artifacts.CIBPresent && coroStopped && pmStopped {
		return newStateView(ClusterStateUnknown, now, []ClusterStateReason{{
			Code: "inconsistent_probe",
			Text: "Pacemaker reported status despite missing corosync.conf/CIB and stopped services",
		}}, pm, "")
	}

	// 6. Check all degraded conditions on the live cluster.
	var degraded []ClusterStateReason
	if pm.Quorum != nil && !*pm.Quorum {
		degraded = append(degraded, ClusterStateReason{
			Code: "quorum_lost",
			Text: "cluster has lost quorum",
		})
	}
	if pm.DCPresent != nil && !*pm.DCPresent {
		degraded = append(degraded, ClusterStateReason{
			Code: "no_dc_elected",
			Text: "Pacemaker has no designated coordinator (DC)",
		})
	}

	var offlineNodes []string
	var uncleanNodes []string
	for _, n := range pm.NodeStates {
		if !n.Online {
			offlineNodes = append(offlineNodes, n.Name)
		}
		if n.Unclean {
			uncleanNodes = append(uncleanNodes, n.Name)
		}
	}
	if len(offlineNodes) > 0 {
		degraded = append(degraded, ClusterStateReason{
			Code: "node_offline",
			Text: "offline cluster node(s): " + strings.Join(offlineNodes, ", "),
		})
	} else if pm.NodesConfigured > 0 && pm.NodesOnline < pm.NodesConfigured {
		degraded = append(degraded, ClusterStateReason{
			Code: "node_offline",
			Text: fmt.Sprintf("only %d of %d configured nodes are online", pm.NodesOnline, pm.NodesConfigured),
		})
	}
	if len(uncleanNodes) > 0 {
		degraded = append(degraded, ClusterStateReason{
			Code: "node_unclean",
			Text: "unclean cluster node(s): " + strings.Join(uncleanNodes, ", "),
		})
	}

	var failedResources []string
	for _, r := range pm.Resources {
		if r.Failed || r.Blocked || r.Orphaned {
			failedResources = append(failedResources, r.ID)
		}
	}
	if len(failedResources) > 0 {
		degraded = append(degraded, ClusterStateReason{
			Code: "resource_failed",
			Text: "failed or blocked cluster resource(s): " + strings.Join(failedResources, ", "),
		})
	}
	if pm.FailedActions > 0 {
		degraded = append(degraded, ClusterStateReason{
			Code: "failed_actions_present",
			Text: fmt.Sprintf("Pacemaker reports %d failed resource action(s)", pm.FailedActions),
		})
	}

	if obs.DRBDProbed && !obs.DRBD.Healthy {
		var drbdIssues []string
		for _, issue := range obs.DRBD.Issues {
			if isDegradingDRBDIssue(issue, obs.DRBDInUseRes) {
				drbdIssues = append(drbdIssues, fmt.Sprintf("%s (%s)", issue.Resource, issue.Kind))
			}
		}
		if len(drbdIssues) > 0 {
			degraded = append(degraded, ClusterStateReason{
				Code: "drbd_inconsistent",
				Text: "DRBD storage degraded: " + strings.Join(drbdIssues, ", "),
			})
		}
	}

	if containsStr(pm.Blockers, "pacemaker_fencing_unconfigured") {
		degraded = append(degraded, ClusterStateReason{
			Code: "fencing_unconfigured",
			Text: "Pacemaker STONITH fencing is disabled or unconfigured",
		})
	}
	if containsStr(pm.Blockers, "pacemaker_needs_multiple_nodes") {
		degraded = append(degraded, ClusterStateReason{
			Code: "single_node_cluster",
			Text: "cluster has fewer than two configured nodes",
		})
	}

	// Reconcile an interrupted transition from a previous process crash against live state.
	if obs.Transition != nil && obs.Transition.Interrupted && !reconciledInterruptedTransition(obs.Transition, pm) {
		degraded = append(degraded, interruptedReason(obs.Transition))
	}

	if len(degraded) > 0 {
		return newStateView(ClusterStateDegraded, now, degraded, pm, "")
	}

	return newStateView(ClusterStateFormed, now, []ClusterStateReason{}, pm, "")
}

func isUnitStopped(state string) bool {
	switch state {
	case "inactive", "failed", "unknown":
		return true
	default:
		return false
	}
}

func isDegradingDRBDIssue(issue DRBDIssue, inUse map[string]bool) bool {
	switch issue.Kind {
	case DRBDKindInconsistent, DRBDKindOutdated, DRBDKindSplitBrain, DRBDKindStandalone:
		return true
	case DRBDKindConnecting:
		return strings.EqualFold(issue.LocalRole, "Primary") || issue.Open || inUse[issue.Resource]
	default:
		return false
	}
}

func interruptedReason(tr *ActiveTransition) ClusterStateReason {
	text := "a previous cluster transition was interrupted; inspect cluster status before mutating"
	if tr != nil && tr.Host != "" {
		text = fmt.Sprintf("previous %s transition for %s was interrupted; inspect cluster status", tr.Kind, tr.Host)
	}
	return ClusterStateReason{Code: "transition_interrupted", Text: text}
}

func reconciledInterruptedTransition(tr *ActiveTransition, pm PacemakerStatus) bool {
	if tr == nil || tr.Host == "" {
		return false
	}
	switch tr.Kind {
	case "join":
		for _, n := range pm.NodeStates {
			if sameHostName(n.Name, tr.Host) && n.Online {
				return true
			}
		}
		return false
	case "remove":
		for _, n := range pm.NodeStates {
			if sameHostName(n.Name, tr.Host) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func parseCRMMonTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, ok := ParseFenceTime(raw); ok {
		return t, true
	}
	for _, layout := range []string{time.ANSIC, time.UnixDate, time.RFC3339} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// ProbeClusterState observes the live cluster without caching and derives the
// authoritative ClusterStateView.
func ProbeClusterState(ctx context.Context, env ClusterEnv, opts ClusterStateProbeOptions) ClusterStateView {
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	staleAfter := opts.StaleAfter
	if staleAfter == 0 {
		staleAfter = DefaultClusterProbeStaleAfter
	}

	obs := ClusterObservations{
		Now:        now,
		StaleAfter: staleAfter,
		Transition: opts.Transition,
	}

	// Probe on-disk config files. The distro packages ship a placeholder
	// corosync.conf (cluster_name plus a loopback-only nodelist) that describes
	// no cluster, and installing the packages leaves an empty CIB behind. Both
	// made a fresh Debian 13 node read as "degraded" and blocked formation.
	if env.CorosyncConf != "" {
		switch _, err := os.Stat(env.CorosyncConf); {
		case err == nil:
			if !corosyncDefaultConfig(env.CorosyncConf) {
				obs.Artifacts.CorosyncConfPresent = true
			}
		case errors.Is(err, fs.ErrNotExist):
		default:
			obs.Artifacts.CorosyncConfErr = true
		}
	}
	if env.CIBPath != "" {
		switch _, err := os.Stat(env.CIBPath); {
		case err == nil:
			if cibDescribesCluster(env.CIBPath) {
				obs.Artifacts.CIBPresent = true
			}
		case errors.Is(err, fs.ErrNotExist):
		default:
			obs.Artifacts.CIBErr = true
		}
	}

	// Probe systemd units via injected CommandRunner.
	if env.Runner != nil {
		obs.Services.Corosync, obs.Services.CorosyncErr = probeUnitState(ctx, env, "corosync")
		obs.Services.Pacemaker, obs.Services.PacemakerErr = probeUnitState(ctx, env, "pacemaker")
	} else {
		obs.Services.CorosyncErr = true
		obs.Services.PacemakerErr = true
	}

	// Probe Pacemaker (reuse caller's observation when provided).
	if opts.Pacemaker != nil {
		obs.Pacemaker = *opts.Pacemaker
		obs.PacemakerProbed = true
	} else if env.Runner != nil {
		obs.Pacemaker = ProbePacemaker(ctx, env.Runner)
		obs.PacemakerProbed = true
	}

	// An empty corosync.conf (the package placeholder, ignored above) plus a CIB
	// that only lists this host is what the package install/stop sequence
	// leaves behind. With pcs reporting "not configured" there is no cluster to
	// protect, so the CIB must not keep the node in "degraded".
	if !obs.Artifacts.CorosyncConfPresent && obs.Pacemaker.State == StateNotConfigured {
		obs.Artifacts.CIBPresent = false
	}

	// Probe DRBD (reuse caller's observation when provided).
	if opts.DRBD != nil {
		obs.DRBD = *opts.DRBD
		obs.DRBDProbed = opts.DRBDProbed
	} else if !opts.SkipDRBDProbe && env.Runner != nil {
		host := ""
		if env.Hostname != nil {
			host, _ = env.Hostname()
		}
		obs.DRBD = ProbeDRBD(ctx, env.Runner, host)
		obs.DRBDProbed = true
	}

	// Check which DRBD resources are referenced by Pacemaker CIB primitives.
	if obs.DRBDProbed && !obs.DRBD.Healthy && env.Runner != nil &&
		(obs.Pacemaker.State == StateObserved || obs.Pacemaker.State == StateBlocked) {
		if cib, err := runReadOnly(ctx, env.Runner, "cluster", "cib"); err == nil {
			obs.DRBDInUseRes = cibDRBDResources(cib)
		}
	}

	return DeriveClusterState(obs)
}

func probeUnitState(ctx context.Context, env ClusterEnv, unit string) (string, bool) {
	out, _ := env.run(ctx, 5*time.Second, "systemctl", "is-active", unit)
	state := strings.TrimSpace(string(out))
	if state == "" {
		return "", true
	}
	return firstWord(state), false
}

func cibDRBDResources(cib []byte) map[string]bool {
	var root xmlElement
	if err := xml.Unmarshal(cib, &root); err != nil {
		return nil
	}
	out := map[string]bool{}
	for _, p := range cibPrimitives(root) {
		if strings.EqualFold(p.Agent, "ocf:linbit:drbd") {
			if name := strings.TrimSpace(p.Params["drbd_resource"]); name != "" {
				out[name] = true
			}
		}
	}
	return out
}

// TransitionPath returns the persisted transition marker path under dataDir.
func TransitionPath(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	return filepath.Join(strings.TrimSpace(dataDir), "ha-cluster-transition.json")
}

// SaveTransition atomically persists an active transition marker so a backend
// restart can reconcile in-flight cluster mutations against live probes.
func SaveTransition(dataDir string, tr ActiveTransition) error {
	p := TransitionPath(dataDir)
	if p == "" {
		return nil
	}
	if tr.PID == 0 {
		tr.PID = os.Getpid()
	}
	if tr.StartedAt.IsZero() {
		tr.StartedAt = time.Now().UTC()
	}
	data, err := json.MarshalIndent(tr, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(p, data, 0o600)
}

// LoadTransition reads any persisted transition marker from disk.
func LoadTransition(dataDir string) (*ActiveTransition, bool) {
	p := TransitionPath(dataDir)
	if p == "" {
		return nil, false
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	var tr ActiveTransition
	if json.Unmarshal(data, &tr) != nil || tr.Kind == "" {
		return nil, false
	}
	return &tr, true
}

// ClearTransition removes the persisted transition marker once the job ends.
func ClearTransition(dataDir string) error {
	p := TransitionPath(dataDir)
	if p == "" {
		return nil
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

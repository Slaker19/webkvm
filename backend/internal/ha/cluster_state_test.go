package ha

import (
	"testing"
	"time"
)

// boolPtr returns a pointer to a bool — helper used by several test fixtures.
func boolPtr(b bool) *bool { return &b }

// nowFixed is a stable time used across all state derivation tests.
var nowFixed = time.Date(2026, 11, 27, 20, 0, 0, 0, time.UTC)

// obsBuilder builds a ClusterObservations for a test case.
type obsBuilder struct {
	obs ClusterObservations
}

func newObs() *obsBuilder {
	return &obsBuilder{obs: ClusterObservations{Now: nowFixed}}
}

// probed marks that the Pacemaker probe was executed (required to avoid unknown).
func (b *obsBuilder) probed() *obsBuilder {
	b.obs.PacemakerProbed = true
	return b
}

func (b *obsBuilder) pm(state string) *obsBuilder {
	b.obs.Pacemaker.State = state
	return b
}

func (b *obsBuilder) quorum(q bool) *obsBuilder {
	b.obs.Pacemaker.Quorum = boolPtr(q)
	return b
}

func (b *obsBuilder) dc(present bool) *obsBuilder {
	b.obs.Pacemaker.DCPresent = boolPtr(present)
	return b
}

func (b *obsBuilder) nodes(configured, online int) *obsBuilder {
	b.obs.Pacemaker.NodesConfigured = configured
	b.obs.Pacemaker.NodesOnline = online
	return b
}

func (b *obsBuilder) nodeStates(states []PacemakerNode) *obsBuilder {
	b.obs.Pacemaker.NodeStates = states
	return b
}

func (b *obsBuilder) corosyncConf(present, err bool) *obsBuilder {
	b.obs.Artifacts.CorosyncConfPresent = present
	b.obs.Artifacts.CorosyncConfErr = err
	return b
}

func (b *obsBuilder) cib(present, err bool) *obsBuilder {
	b.obs.Artifacts.CIBPresent = present
	b.obs.Artifacts.CIBErr = err
	return b
}

func (b *obsBuilder) services(coro, pm string) *obsBuilder {
	b.obs.Services.Corosync = coro
	b.obs.Services.Pacemaker = pm
	return b
}

func (b *obsBuilder) transition(kind, jobID, host string, interrupted bool) *obsBuilder {
	b.obs.Transition = &ActiveTransition{Kind: kind, JobID: jobID, Host: host, Interrupted: interrupted}
	return b
}

func (b *obsBuilder) blockers(bl ...string) *obsBuilder {
	b.obs.Pacemaker.Blockers = append(b.obs.Pacemaker.Blockers, bl...)
	return b
}

func (b *obsBuilder) staleAfter(d time.Duration) *obsBuilder {
	b.obs.StaleAfter = d
	return b
}

func (b *obsBuilder) build() ClusterObservations { return b.obs }

// absenceObs returns a fully-absent observation: no corosync.conf, no CIB,
// services stopped, Pacemaker reports not_configured and was probed.
func absenceObs() ClusterObservations {
	return newObs().
		probed().
		pm(StateNotConfigured).
		corosyncConf(false, false).
		cib(false, false).
		services("inactive", "inactive").
		build()
}

// formedObs returns a healthy, formed 3-node cluster observation.
func formedObs() ClusterObservations {
	return newObs().
		probed().
		pm(StateObserved).
		quorum(true).
		dc(true).
		nodes(3, 3).
		nodeStates([]PacemakerNode{
			{Name: "n1", Online: true},
			{Name: "n2", Online: true},
			{Name: "n3", Online: true},
		}).
		corosyncConf(true, false).
		cib(true, false).
		services("active", "active").
		build()
}

// TestDeriveClusterState_Absent verifies that definitively absent conditions
// produce the absent state with an empty reasons list.
func TestDeriveClusterState_Absent(t *testing.T) {
	v := DeriveClusterState(absenceObs())
	if v.State != ClusterStateAbsent {
		t.Fatalf("want absent, got %s (reasons: %v)", v.State, v.Reasons)
	}
	if len(v.Reasons) != 0 {
		t.Fatalf("want no reasons for absent, got %v", v.Reasons)
	}
	if v.JobID != "" {
		t.Fatalf("absent must have no jobID, got %s", v.JobID)
	}
	assertActions(t, "absent", v.AllowedActions,
		[]string{ActionFormCluster, ActionAuthHosts, ActionViewDiagnostics})
}

// TestDeriveClusterState_Formed verifies a healthy cluster produces formed with
// the full mutation action set enabled.
func TestDeriveClusterState_Formed(t *testing.T) {
	v := DeriveClusterState(formedObs())
	if v.State != ClusterStateFormed {
		t.Fatalf("want formed, got %s (reasons: %v)", v.State, v.Reasons)
	}
	if len(v.Reasons) != 0 {
		t.Fatalf("want no reasons for formed, got %v", v.Reasons)
	}
	assertActions(t, "formed", v.AllowedActions,
		[]string{ActionAuthHosts, ActionJoinNode, ActionRemoveNode, ActionStandbyNode, ActionFenceTest, ActionViewDiagnostics})
}

// TestDeriveClusterState_Forming verifies that an in-flight setup job maps to
// forming, exposes the jobID, and restricts actions.
func TestDeriveClusterState_Forming_Setup(t *testing.T) {
	obs := absenceObs()
	obs.Transition = &ActiveTransition{Kind: "setup", JobID: "job_setup_1", Interrupted: false}
	v := DeriveClusterState(obs)
	if v.State != ClusterStateForming {
		t.Fatalf("want forming, got %s", v.State)
	}
	if v.JobID != "job_setup_1" {
		t.Fatalf("want job_setup_1, got %s", v.JobID)
	}
	if !v.HasReason("setup_job_running") {
		t.Fatal("want reason setup_job_running")
	}
	assertActions(t, "forming/setup", v.AllowedActions,
		[]string{ActionViewDiagnostics, ActionViewJob})
}

// TestDeriveClusterState_Forming_Join verifies in-flight join transition.
func TestDeriveClusterState_Forming_Join(t *testing.T) {
	obs := formedObs()
	obs.Transition = &ActiveTransition{Kind: "join", JobID: "job_join_42", Host: "n4", Interrupted: false}
	v := DeriveClusterState(obs)
	if v.State != ClusterStateForming {
		t.Fatalf("want forming, got %s", v.State)
	}
	if v.JobID != "job_join_42" {
		t.Fatalf("want job_join_42, got %s", v.JobID)
	}
	if !v.HasReason("join_job_running") {
		t.Fatal("want reason join_job_running")
	}
}

// TestDeriveClusterState_Removing verifies in-flight remove transition.
func TestDeriveClusterState_Removing(t *testing.T) {
	obs := formedObs()
	obs.Transition = &ActiveTransition{Kind: "remove", JobID: "job_remove_1", Host: "n3", Interrupted: false}
	v := DeriveClusterState(obs)
	if v.State != ClusterStateRemoving {
		t.Fatalf("want removing, got %s", v.State)
	}
	if v.JobID != "job_remove_1" {
		t.Fatalf("want job_remove_1, got %s", v.JobID)
	}
	assertActions(t, "removing", v.AllowedActions,
		[]string{ActionViewDiagnostics, ActionViewJob})
}

// TestDeriveClusterState_Degraded_NodeOffline verifies an offline node causes
// degraded and disables destructive actions.
func TestDeriveClusterState_Degraded_NodeOffline(t *testing.T) {
	obs := formedObs()
	obs.Pacemaker.NodeStates = []PacemakerNode{
		{Name: "n1", Online: true},
		{Name: "n2", Online: false}, // offline
		{Name: "n3", Online: true},
	}
	obs.Pacemaker.NodesOnline = 2
	v := DeriveClusterState(obs)
	if v.State != ClusterStateDegraded {
		t.Fatalf("want degraded, got %s", v.State)
	}
	if !v.HasReason("node_offline") {
		t.Fatalf("want node_offline reason, got %v", v.Reasons)
	}
	// degraded only allows diagnostics
	assertActions(t, "degraded/node_offline", v.AllowedActions,
		[]string{ActionViewDiagnostics})
	// join/remove/fence are explicitly NOT allowed
	assertNotAllowed(t, "degraded/node_offline", v, ActionJoinNode)
	assertNotAllowed(t, "degraded/node_offline", v, ActionRemoveNode)
	assertNotAllowed(t, "degraded/node_offline", v, ActionFenceTest)
}

// TestDeriveClusterState_Degraded_QuorumLost verifies quorum loss produces degraded.
func TestDeriveClusterState_Degraded_QuorumLost(t *testing.T) {
	obs := formedObs()
	obs.Pacemaker.Quorum = boolPtr(false)
	v := DeriveClusterState(obs)
	if v.State != ClusterStateDegraded {
		t.Fatalf("want degraded, got %s", v.State)
	}
	if !v.HasReason("quorum_lost") {
		t.Fatalf("want quorum_lost reason, got %v", v.Reasons)
	}
}

// TestDeriveClusterState_Degraded_FailedActions verifies failed resource
// actions cause degraded.
func TestDeriveClusterState_Degraded_FailedActions(t *testing.T) {
	obs := formedObs()
	obs.Pacemaker.FailedActions = 2
	v := DeriveClusterState(obs)
	if v.State != ClusterStateDegraded {
		t.Fatalf("want degraded, got %s", v.State)
	}
	if !v.HasReason("failed_actions_present") {
		t.Fatalf("want failed_actions_present, got %v", v.Reasons)
	}
}

// TestDeriveClusterState_Degraded_DRBD verifies DRBD inconsistency causes degraded.
func TestDeriveClusterState_Degraded_DRBD(t *testing.T) {
	obs := formedObs()
	obs.DRBDProbed = true
	obs.DRBD = DRBDHealth{
		Healthy: false,
		Issues: []DRBDIssue{
			{Resource: "r0", Kind: DRBDKindInconsistent, LocalRole: "Primary"},
		},
	}
	v := DeriveClusterState(obs)
	if v.State != ClusterStateDegraded {
		t.Fatalf("want degraded, got %s", v.State)
	}
	if !v.HasReason("drbd_inconsistent") {
		t.Fatalf("want drbd_inconsistent, got %v", v.Reasons)
	}
}

// TestDeriveClusterState_Degraded_InterruptedTransition verifies that a
// crashed (interrupted) transition leaves the cluster in degraded until
// reconciled.
func TestDeriveClusterState_Degraded_InterruptedTransition(t *testing.T) {
	obs := formedObs()
	// join for n4 was interrupted (from a previous process crash)
	obs.Transition = &ActiveTransition{Kind: "join", JobID: "job_j", Host: "n4", Interrupted: true}
	// n4 is NOT online (join didn't complete) → not reconciled → degraded
	v := DeriveClusterState(obs)
	if v.State != ClusterStateDegraded {
		t.Fatalf("want degraded from interrupted join, got %s", v.State)
	}
	if !v.HasReason("transition_interrupted") {
		t.Fatalf("want transition_interrupted, got %v", v.Reasons)
	}
}

// TestDeriveClusterState_InterruptedTransition_Reconciled verifies that an
// interrupted join is reconciled (and ignored) when the target node IS online.
func TestDeriveClusterState_InterruptedTransition_Reconciled(t *testing.T) {
	obs := formedObs()
	// Add n4 online in Pacemaker (join actually completed before crash)
	obs.Pacemaker.NodeStates = append(obs.Pacemaker.NodeStates, PacemakerNode{Name: "n4", Online: true})
	obs.Transition = &ActiveTransition{Kind: "join", JobID: "job_j2", Host: "n4", Interrupted: true}
	v := DeriveClusterState(obs)
	if v.State != ClusterStateFormed {
		t.Fatalf("want formed after reconciled interrupted join, got %s (reasons: %v)", v.State, v.Reasons)
	}
}

// TestDeriveClusterState_Unknown_NoPacemakerProbe verifies that failure to
// probe Pacemaker produces unknown (fail-closed), not absent.
func TestDeriveClusterState_Unknown_NoPacemakerProbe(t *testing.T) {
	obs := newObs().
		// PacemakerProbed intentionally NOT set (zero value = false)
		corosyncConf(false, false).
		cib(false, false).
		services("inactive", "inactive").
		build()
	v := DeriveClusterState(obs)
	if v.State != ClusterStateUnknown {
		t.Fatalf("want unknown when probe not executed, got %s", v.State)
	}
	if !v.HasReason("probe_unavailable") {
		t.Fatalf("want probe_unavailable, got %v", v.Reasons)
	}
	// FAIL-CLOSED: no mutations allowed
	assertNotAllowed(t, "unknown/no_probe", v, ActionFormCluster)
	assertNotAllowed(t, "unknown/no_probe", v, ActionJoinNode)
	assertNotAllowed(t, "unknown/no_probe", v, ActionRemoveNode)
	assertNotAllowed(t, "unknown/no_probe", v, ActionFenceTest)
	assertNotAllowed(t, "unknown/no_probe", v, ActionStandbyNode)
	// only view is allowed
	if !v.ActionAllowed(ActionViewDiagnostics) {
		t.Fatal("diagnostics must always be allowed in unknown state")
	}
}

// TestDeriveClusterState_Unknown_ArtifactError verifies unreadable
// corosync.conf triggers unknown.
func TestDeriveClusterState_Unknown_ArtifactError(t *testing.T) {
	obs := newObs().
		probed().
		pm(StateObserved).
		corosyncConf(false, true). // err reading
		cib(true, false).
		services("active", "active").
		build()
	v := DeriveClusterState(obs)
	if v.State != ClusterStateUnknown {
		t.Fatalf("want unknown on artifact err, got %s", v.State)
	}
	if !v.HasReason("artifact_check_failed") {
		t.Fatalf("want artifact_check_failed, got %v", v.Reasons)
	}
	assertNotAllowed(t, "unknown/artifact_err", v, ActionFormCluster)
}

// TestDeriveClusterState_Unknown_PcsNotInstalled verifies that StateNotInstalled
// also produces unknown (not absent — we didn't verify absence fully).
func TestDeriveClusterState_Unknown_PcsNotInstalled(t *testing.T) {
	obs := newObs().
		probed().
		pm(StateNotInstalled).
		corosyncConf(false, false).
		cib(false, false).
		services("inactive", "inactive").
		build()
	v := DeriveClusterState(obs)
	if v.State != ClusterStateUnknown {
		t.Fatalf("want unknown for not_installed, got %s", v.State)
	}
	if !v.HasReason("pcs_unreachable") {
		t.Fatalf("want pcs_unreachable, got %v", v.Reasons)
	}
}

// TestDeriveClusterState_Unknown_ServiceError verifies that an error reading
// systemd service state also fails closed to unknown.
func TestDeriveClusterState_Unknown_ServiceError(t *testing.T) {
	obs := newObs().
		probed().
		pm(StateObserved).
		corosyncConf(true, false).
		cib(true, false).
		build()
	obs.Services.CorosyncErr = true  // couldn't probe
	obs.Services.PacemakerErr = true // couldn't probe
	v := DeriveClusterState(obs)
	if v.State != ClusterStateUnknown {
		t.Fatalf("want unknown on service probe err, got %s", v.State)
	}
	if !v.HasReason("service_state_unknown") {
		t.Fatalf("want service_state_unknown, got %v", v.Reasons)
	}
}

// TestDeriveClusterState_Unknown_StaleProbe verifies that an observation that
// is older than StaleAfter produces unknown.
func TestDeriveClusterState_Unknown_StaleProbe(t *testing.T) {
	staleTs := nowFixed.Add(-10 * time.Minute).Format(time.ANSIC)
	obs := formedObs()
	obs.StaleAfter = 5 * time.Minute
	obs.Pacemaker.LastUpdate = staleTs
	v := DeriveClusterState(obs)
	if v.State != ClusterStateUnknown {
		t.Fatalf("want unknown on stale probe, got %s", v.State)
	}
	if !v.HasReason("probe_stale") {
		t.Fatalf("want probe_stale, got %v", v.Reasons)
	}
}

// TestDeriveClusterState_Unknown_FailClosed is the explicit fail-closed test:
// an ambiguous combination (pcs reports observed but no artifacts and stopped
// services) must NEVER be treated as absent.
func TestDeriveClusterState_Unknown_FailClosed(t *testing.T) {
	obs := newObs().
		probed().
		pm(StateObserved).
		quorum(true).
		// No artifacts and services stopped = inconsistent
		corosyncConf(false, false).
		cib(false, false).
		services("inactive", "inactive").
		build()
	v := DeriveClusterState(obs)
	// Must NOT be absent; must be unknown (inconsistent_probe).
	if v.State == ClusterStateAbsent {
		t.Fatal("fail-closed violation: inconsistent probe must not produce absent")
	}
	if v.State != ClusterStateUnknown {
		t.Fatalf("want unknown for inconsistent probe, got %s", v.State)
	}
	if !v.HasReason("inconsistent_probe") {
		t.Fatalf("want inconsistent_probe, got %v", v.Reasons)
	}
	assertNotAllowed(t, "unknown/fail_closed", v, ActionFormCluster)
	assertNotAllowed(t, "unknown/fail_closed", v, ActionJoinNode)
}

// TestDeriveClusterState_AllowedActions_Matrix ensures the allowedActions for
// every state match the documented matrix exactly.
func TestDeriveClusterState_AllowedActions_Matrix(t *testing.T) {
	matrix := []struct {
		name    string
		obs     ClusterObservations
		state   string
		allowed []string
	}{
		{
			name:  "absent",
			obs:   absenceObs(),
			state: ClusterStateAbsent,
			allowed: []string{
				ActionFormCluster, ActionAuthHosts, ActionViewDiagnostics,
			},
		},
		{
			name:  "formed",
			obs:   formedObs(),
			state: ClusterStateFormed,
			allowed: []string{
				ActionAuthHosts, ActionJoinNode, ActionRemoveNode,
				ActionStandbyNode, ActionFenceTest, ActionViewDiagnostics,
			},
		},
		{
			name: "forming/setup",
			obs: func() ClusterObservations {
				o := absenceObs()
				o.Transition = &ActiveTransition{Kind: "setup", JobID: "j1"}
				return o
			}(),
			state:   ClusterStateForming,
			allowed: []string{ActionViewDiagnostics, ActionViewJob},
		},
		{
			name: "removing",
			obs: func() ClusterObservations {
				o := formedObs()
				o.Transition = &ActiveTransition{Kind: "remove", JobID: "j2", Host: "n3"}
				return o
			}(),
			state:   ClusterStateRemoving,
			allowed: []string{ActionViewDiagnostics, ActionViewJob},
		},
		{
			name: "degraded",
			obs: func() ClusterObservations {
				o := formedObs()
				o.Pacemaker.Quorum = boolPtr(false)
				return o
			}(),
			state:   ClusterStateDegraded,
			allowed: []string{ActionViewDiagnostics},
		},
		{
			name:    "unknown",
			obs:     newObs().build(), // PacemakerProbed=false → unknown
			state:   ClusterStateUnknown,
			allowed: []string{ActionViewDiagnostics},
		},
	}

	for _, tc := range matrix {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			v := DeriveClusterState(tc.obs)
			if v.State != tc.state {
				t.Fatalf("state: want %s got %s (reasons: %v)", tc.state, v.State, v.Reasons)
			}
			assertActions(t, tc.name, v.AllowedActions, tc.allowed)
		})
	}
}

// TestActionAllowed_NilSafe verifies that ActionAllowed never panics on empty
// or nil AllowedActions.
func TestActionAllowed_NilSafe(t *testing.T) {
	v := ClusterStateView{State: ClusterStateUnknown}
	if v.ActionAllowed(ActionFormCluster) {
		t.Fatal("empty AllowedActions must not allow anything")
	}
	v2 := ClusterStateView{State: ClusterStateUnknown, AllowedActions: []string{}}
	if v2.ActionAllowed("any_action") {
		t.Fatal("empty AllowedActions must not allow anything")
	}
}

// TestSaveLoadClearTransition verifies the transition persistence round-trip.
func TestSaveLoadClearTransition(t *testing.T) {
	dir := t.TempDir()
	tr := ActiveTransition{Kind: "join", JobID: "job_xyz", Host: "n5"}
	if err := SaveTransition(dir, tr); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, ok := LoadTransition(dir)
	if !ok {
		t.Fatal("expected transition to be loaded")
	}
	if loaded.Kind != "join" || loaded.JobID != "job_xyz" || loaded.Host != "n5" {
		t.Fatalf("loaded mismatch: %+v", loaded)
	}
	if err := ClearTransition(dir); err != nil {
		t.Fatalf("clear: %v", err)
	}
	_, ok = LoadTransition(dir)
	if ok {
		t.Fatal("transition must be absent after clear")
	}
}

// TestClearTransition_Idempotent verifies that clearing a non-existent marker
// is not an error.
func TestClearTransition_Idempotent(t *testing.T) {
	dir := t.TempDir()
	if err := ClearTransition(dir); err != nil {
		t.Fatalf("clear of absent transition should not error: %v", err)
	}
}

// assertActions verifies that the actual allowed actions set matches expected
// exactly (order-independent).
func assertActions(t *testing.T, label string, actual, expected []string) {
	t.Helper()
	if len(actual) != len(expected) {
		t.Errorf("%s: allowedActions len=%d want %d\n  got:  %v\n  want: %v",
			label, len(actual), len(expected), actual, expected)
		return
	}
	want := make(map[string]bool, len(expected))
	for _, a := range expected {
		want[a] = true
	}
	for _, a := range actual {
		if !want[a] {
			t.Errorf("%s: unexpected action %q in %v", label, a, actual)
		}
	}
}

// assertNotAllowed verifies that the given action is NOT in the allowed set.
func assertNotAllowed(t *testing.T, label string, v ClusterStateView, action string) {
	t.Helper()
	if v.ActionAllowed(action) {
		t.Errorf("%s: action %q must NOT be allowed in state %s", label, action, v.State)
	}
}

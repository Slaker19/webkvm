package ha

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func watchObs(down string, quorum bool, placement string) ClusterObservation {
	st := PacemakerStatus{State: StateObserved, NodesConfigured: 3, NodesOnline: 3, Quorum: &quorum}
	for _, n := range []string{"n1", "n2", "n3"} {
		st.NodeStates = append(st.NodeStates, PacemakerNode{Name: n, Online: n != down})
	}
	return ClusterObservation{Status: st, Workloads: []Workload{{Key: "kvm:web", Name: "web", Managed: true, State: WorkloadStarted, Node: placement}}}
}

func newWatcher(dir string, obs *ClusterObservation, got *[]string) *ClusterWatcher {
	return &ClusterWatcher{
		DataDir: dir, Self: "n1",
		Enabled: func() bool { return true },
		Notify:  func(level, subject, _ string) { *got = append(*got, level+": "+subject) },
		Observe: func(context.Context) ClusterObservation { return *obs },
	}
}

func TestClusterWatcherTransitions(t *testing.T) {
	var obs ClusterObservation
	var got []string
	dir := t.TempDir()
	w := newWatcher(dir, &obs, &got)
	step := func(name string, o ClusterObservation, want ...string) {
		t.Helper()
		obs, got = o, nil
		w.Tick(context.Background())
		if !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", name, got, want)
		}
	}
	step("healthy", watchObs("", true, "n1"))
	step("manual move is silent", watchObs("", true, "n2"))
	step("node down", watchObs("n2", true, ""), "critical: Cluster node n2 is down")
	step("told once", watchObs("n2", true, ""))

	// The WebKVM that was reporting fails over: another process, same data.
	w = newWatcher(dir, &obs, &got)
	step("failover seen by the new process", watchObs("n2", true, "n3"), "warning: Failover of web")
	step("node back", watchObs("", true, "n3"), "info: Cluster node n2 is back")
	step("quorum lost", watchObs("", false, "n3"), "critical: Cluster quorum lost")
	step("quorum back", watchObs("", true, "n3"), "info: Cluster quorum restored")

	// n3 was fenced and rebooted between two checks: it is already online.
	o := watchObs("", true, "n1")
	o.Status.FenceEvents = []FenceEvent{{Target: "n3", Action: "reboot", Status: "success", Completed: "2026-12-22 21:00:00 +01:00"}}
	step("fast fence", o, "critical: Cluster node n3 was fenced", "warning: Failover of web")
	step("fence told once", o)

	o.Workloads[0].State = WorkloadFailed
	o.DRBD.Issues = []DRBDIssue{{Resource: "r0", Peer: "n2", Severity: DRBDSeverityWarning, Kind: DRBDKindConnecting}}
	step("workload and DRBD", o, "critical: Cluster workload web is failed", "warning: DRBD r0 is not replicating to n2")
	o.Workloads = nil // CIB unreadable: nothing is known about workloads
	step("no guess without the CIB", o)
	cleaned := watchObs("", true, "")
	cleaned.Workloads[0].State = WorkloadStopped
	step("failures cleared but not running", cleaned, "info: DRBD r0 replicates to n2 again")
	step("all well", watchObs("", true, "n1"), "info: Cluster workload web recovered")

	dead := ClusterObservation{Status: PacemakerStatus{State: StateError}}
	step("first miss", dead)
	step("second miss", dead)
	step("third miss", dead, "critical: Cluster status unavailable")
	step("still silent", dead)
	step("answers", watchObs("", true, "n1"), "info: Cluster status available again")
}

// A cluster being formed, or a node that has just booted: Pacemaker answers
// before it has joined and lists every node as offline.
func TestClusterWatcherPacemakerStarting(t *testing.T) {
	var got []string
	starting := watchObs("", false, "")
	for i := range starting.Status.NodeStates {
		starting.Status.NodeStates[i].Online = false
	}
	obs := starting
	w := newWatcher(t.TempDir(), &obs, &got)
	w.Tick(context.Background())
	obs = watchObs("", true, "n1")
	w.Tick(context.Background())
	obs = starting
	w.Tick(context.Background())
	obs = watchObs("", true, "n1")
	w.Tick(context.Background())
	if len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

func TestClusterWatcherFirstLook(t *testing.T) {
	var got []string
	obs := watchObs("n3", true, "n1")
	obs.Status.FenceEvents = []FenceEvent{{Target: "n3", Action: "reboot", Status: "success", Completed: "2026-12-01 10:00:00Z"}}
	w := newWatcher(t.TempDir(), &obs, &got)
	w.Tick(context.Background())
	// A node that is down now matters; a fence of three weeks ago does not.
	if len(got) != 1 || !strings.Contains(got[0], "n3 is down") {
		t.Fatalf("got %q", got)
	}
	w.Enabled = func() bool { return false }
	w.Observe = func(context.Context) ClusterObservation { t.Fatal("probed with the module off"); return obs }
	w.Tick(context.Background())
}

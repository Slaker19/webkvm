package ha

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"webkvm/internal/safego"
	"webkvm/internal/sysutil"
)

// clusterAlertState is what the watcher saw last. It is saved in DATA_DIR so
// a WebKVM that has just failed over with its data still notices what changed.
type clusterAlertState struct {
	Seen       bool              `json:"seen"`
	DownNodes  []string          `json:"down_nodes,omitempty"`
	NoQuorum   bool              `json:"no_quorum,omitempty"`
	Unreadable bool              `json:"unreadable,omitempty"`
	Placement  map[string]string `json:"placement,omitempty"` // workload key -> node
	Broken     []string          `json:"broken,omitempty"`    // workload keys failed or blocked
	DRBD       []string          `json:"drbd,omitempty"`      // resource/peer
	LastFence  time.Time         `json:"last_fence"`
}

// ClusterObservation is one read-only look at the cluster.
type ClusterObservation struct {
	Status PacemakerStatus
	// Workloads is nil when the CIB could not be read.
	Workloads []Workload
	DRBD      DRBDHealth
}

// ClusterAlert is one notification.
type ClusterAlert struct{ Level, Subject, Message string }

// clusterUnreadableAfter is how many probes in a row may fail before saying
// so: pcs is unavailable for a moment on every cluster restart.
const clusterUnreadableAfter = 3

// ClusterWatcher turns changes in the cluster into notifications: nodes,
// quorum, fencing, failovers, broken workloads and DRBD replication. It only
// reads. Every WebKVM with notification channels reports on its own: a node
// that stayed quiet because another one was expected to speak would hide the
// very failure this exists for.
type ClusterWatcher struct {
	DataDir string
	Self    string
	Enabled func() bool
	CPGroup func() string
	Notify  func(level, subject, message string)
	Runner  sysutil.CommandRunner
	Logger  *slog.Logger
	Observe func(context.Context) ClusterObservation // test hook

	state    clusterAlertState
	loaded   bool
	failures int
}

func (w *ClusterWatcher) path() string { return filepath.Join(w.DataDir, "cluster-alerts.json") }

// Run checks every interval until ctx ends.
func (w *ClusterWatcher) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			func() {
				defer safego.Recover("cluster_alerts")
				w.Tick(ctx)
			}()
		}
	}
}

// Tick performs one check. Nothing is executed while the module is off.
func (w *ClusterWatcher) Tick(ctx context.Context) {
	if w.Enabled == nil || !w.Enabled() {
		return
	}
	if !w.loaded {
		w.loaded = true
		if b, err := os.ReadFile(w.path()); err == nil {
			if json.Unmarshal(b, &w.state) != nil {
				w.state = clusterAlertState{}
			}
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	observe := w.Observe
	if observe == nil {
		observe = w.probe
	}
	obs := observe(cctx)
	if ctx.Err() != nil {
		return
	}
	next, alerts := w.compare(obs)
	before, _ := json.Marshal(w.state)
	w.state = next
	if after, err := json.Marshal(next); err == nil && string(after) != string(before) {
		// Saved before sending: a crash loses a notice, it does not repeat it.
		if err := WriteFileAtomic(w.path(), after, 0o600); err != nil && w.Logger != nil {
			w.Logger.Warn("cluster_alerts_state_save_failed", "err", err)
		}
	}
	for _, a := range alerts {
		w.Notify(a.Level, a.Subject, a.Message+" Reported by "+w.Self+".")
	}
}

func (w *ClusterWatcher) probe(ctx context.Context) ClusterObservation {
	runner := w.Runner
	if runner == nil {
		runner = sysutil.DefaultRunner
	}
	obs := ClusterObservation{Status: ProbePacemaker(ctx, runner)}
	if len(obs.Status.NodeStates) == 0 {
		return obs
	}
	group := ""
	if w.CPGroup != nil {
		group = w.CPGroup()
	}
	if list, err := ManagedWorkloads(ctx, runner, group); err == nil {
		obs.Workloads = append([]Workload{}, list...) // never nil: nil means unread
	}
	obs.DRBD = ProbeDRBD(ctx, runner, w.Self)
	return obs
}

// compare derives the next state and the alerts between the two.
func (w *ClusterWatcher) compare(obs ClusterObservation) (clusterAlertState, []ClusterAlert) {
	prev, next := w.state, w.state
	var out []ClusterAlert
	add := func(level, subject, format string, args ...any) {
		out = append(out, ClusterAlert{level, subject, fmt.Sprintf(format, args...)})
	}
	st := obs.Status
	switch st.State {
	case StateNotInstalled, StateNotConfigured:
		// No cluster here (any more): start afresh if one is formed.
		w.failures = 0
		return clusterAlertState{}, nil
	}
	// A Pacemaker that is starting answers before it has joined: it lists every
	// node as offline, itself included. That says nothing about the nodes.
	joined := slices.ContainsFunc(st.NodeStates, func(n PacemakerNode) bool { return n.Online })
	if !joined {
		w.failures++
		if w.failures >= clusterUnreadableAfter && prev.Seen && !prev.Unreadable {
			next.Unreadable = true
			add("critical", "Cluster status unavailable", "Pacemaker has not given a usable status in the last %d checks.", w.failures)
		}
		return next, out
	}
	w.failures = 0
	if prev.Unreadable {
		next.Unreadable = false
		add("info", "Cluster status available again", "Pacemaker answers again.")
	}
	next.Seen = true

	// Nodes.
	next.DownNodes = nil
	for _, n := range st.NodeStates {
		if !n.Online || n.Unclean {
			next.DownNodes = append(next.DownNodes, n.Name)
		}
	}
	slices.Sort(next.DownNodes)
	for _, n := range next.DownNodes {
		if !slices.Contains(prev.DownNodes, n) {
			add("critical", "Cluster node "+n+" is down", "Pacemaker reports %s as offline or unclean (%d of %d nodes online).", n, st.NodesOnline, st.NodesConfigured)
		}
	}
	for _, n := range prev.DownNodes {
		known := slices.ContainsFunc(st.NodeStates, func(s PacemakerNode) bool { return s.Name == n })
		if known && !slices.Contains(next.DownNodes, n) {
			add("info", "Cluster node "+n+" is back", "Pacemaker reports %s online again.", n)
		}
	}

	// Quorum. Unknown keeps the last answer.
	if st.Quorum != nil {
		next.NoQuorum = !*st.Quorum
		if next.NoQuorum && !prev.NoQuorum {
			add("critical", "Cluster quorum lost", "This side of the cluster has no quorum: Pacemaker will not start or move workloads here.")
		} else if !next.NoQuorum && prev.NoQuorum {
			add("info", "Cluster quorum restored", "The cluster has quorum again.")
		}
	}

	// Fencing. The history is newest first; the first look only takes note.
	fenced := map[string]bool{}
	for i := len(st.FenceEvents) - 1; i >= 0; i-- {
		ev := st.FenceEvents[i]
		at, ok := ParseFenceTime(ev.Completed)
		if !ok || !at.After(prev.LastFence) || (ev.Status != "success" && ev.Status != "failed") {
			continue
		}
		if at.After(next.LastFence) {
			next.LastFence = at
		}
		if !prev.Seen || (ev.Action != "reboot" && ev.Action != "off") {
			continue
		}
		if ev.Successful() {
			fenced[ev.Target] = true
			add("critical", "Cluster node "+ev.Target+" was fenced", "The cluster forced a %s of %s at %s.", ev.Action, ev.Target, at.Format("2006-01-02 15:04:05 MST"))
		} else {
			add("critical", "Fencing of "+ev.Target+" failed", "The cluster could not %s %s; its workloads stay blocked until it is confirmed off.", ev.Action, ev.Target)
		}
	}

	// Workloads.
	if obs.Workloads != nil {
		next.Placement, next.Broken = map[string]string{}, nil
		for _, wl := range obs.Workloads {
			if !wl.Managed {
				// In maintenance: keep the last known place, say nothing.
				if n := prev.Placement[wl.Key]; n != "" {
					next.Placement[wl.Key] = n
				}
				continue
			}
			was, now := prev.Placement[wl.Key], wl.Node
			if now == "" {
				now = was // between two nodes: decide when it lands
			}
			if now != "" {
				next.Placement[wl.Key] = now
			}
			if was != "" && now != was {
				failedThere := slices.ContainsFunc(wl.Failures, func(f WorkloadFailure) bool { return f.Node == was })
				// A move requested by a person leaves the old node healthy.
				if fenced[was] || failedThere || slices.Contains(next.DownNodes, was) || slices.Contains(prev.DownNodes, was) {
					add("warning", "Failover of "+wl.Name, "%s moved from %s to %s after a failure.", wl.Name, was, now)
				}
			}
			if wl.State == WorkloadFailed || wl.State == WorkloadBlocked {
				next.Broken = append(next.Broken, wl.Key)
				if !slices.Contains(prev.Broken, wl.Key) {
					add("critical", "Cluster workload "+wl.Name+" is "+wl.State, "Pacemaker cannot keep %s running; check its failures in Nodes.", wl.Name)
				}
			} else if slices.Contains(prev.Broken, wl.Key) {
				switch wl.State {
				case WorkloadStarted:
					add("info", "Cluster workload "+wl.Name+" recovered", "%s is running on %s.", wl.Name, wl.Node)
				case WorkloadStopped, WorkloadStarting:
					next.Broken = append(next.Broken, wl.Key) // its failures were cleared, but it is not running yet
				}
			}
		}
		slices.Sort(next.Broken)
	}

	// DRBD replication.
	next.DRBD = nil
	for _, is := range obs.DRBD.Issues {
		key := is.Resource + "/" + is.Peer
		if slices.Contains(next.DRBD, key) {
			continue
		}
		next.DRBD = append(next.DRBD, key)
		if !slices.Contains(prev.DRBD, key) {
			add(is.Severity, "DRBD "+is.Resource+" is not replicating to "+is.Peer, "%s (connection %s, peer disk %s).", strings.ReplaceAll(is.Kind, "_", " "), is.PeerConnection, is.PeerDisk)
		}
	}
	slices.Sort(next.DRBD)
	for _, key := range prev.DRBD {
		if !slices.Contains(next.DRBD, key) {
			res, peer, _ := strings.Cut(key, "/")
			add("info", "DRBD "+res+" replicates to "+peer+" again", "The connection is healthy.")
		}
	}
	return next, out
}

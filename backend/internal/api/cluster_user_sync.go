package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"webkvm/internal/nodes"
	"webkvm/internal/safego"
)

type clusterUserSync struct {
	mu   sync.Mutex
	kick chan struct{}

	statusMu sync.RWMutex
	status   clusterUserSyncStatus
}

type userSyncPeerResult struct {
	Node          string    `json:"node"`
	Status        string    `json:"status,omitempty"` // ok | conflict | upgrade_required | error
	Code          string    `json:"code,omitempty"`
	Pending       bool      `json:"pending,omitempty"`
	LastAttempt   time.Time `json:"last_attempt,omitempty"`
	Applied       int       `json:"applied"`
	Deleted       int       `json:"deleted"`
	Conflicts     []string  `json:"conflicts,omitempty"`
	TeamsApplied  int       `json:"teams_applied,omitempty"`
	TeamsDeleted  int       `json:"teams_deleted,omitempty"`
	TeamConflicts []string  `json:"team_conflicts,omitempty"`
	Error         string    `json:"error,omitempty"`
}

type clusterUserSyncStatus struct {
	LastRun         time.Time            `json:"last_run,omitempty"`
	Peers           []userSyncPeerResult `json:"peers"`
	Pending         bool                 `json:"pending"`
	UpgradeRequired []string             `json:"upgrade_required,omitempty"`
	Conflicts       []string             `json:"conflicts,omitempty"`
	TeamConflicts   []string             `json:"team_conflicts,omitempty"`
}

func classifySyncError(msg string) (code, status string) {
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "returned http 405") ||
		strings.Contains(lower, "returned http 404") ||
		strings.Contains(lower, "returned http 501") {
		return "peer_upgrade_required", "upgrade_required"
	}
	return "sync_failed", "error"
}

func appendUniqueStrings(dst []string, items ...string) []string {
	for _, item := range items {
		if item == "" {
			continue
		}
		found := false
		for _, existing := range dst {
			if existing == item {
				found = true
				break
			}
		}
		if !found {
			dst = append(dst, item)
		}
	}
	return dst
}

func (s *clusterUserSync) recordStatus(results []userSyncPeerResult, now time.Time) []userSyncPeerResult {
	peers := append([]userSyncPeerResult(nil), results...)
	status := clusterUserSyncStatus{
		LastRun: now,
		Peers:   peers,
	}
	for i := range peers {
		p := &peers[i]
		p.LastAttempt = now
		if p.Error == "" {
			if len(p.Conflicts) > 0 || len(p.TeamConflicts) > 0 {
				p.Status = "conflict"
			} else {
				p.Status = "ok"
			}
		} else if p.Status == "" {
			p.Code, p.Status = classifySyncError(p.Error)
		}
		if p.Pending {
			status.Pending = true
		}
		if p.Code == "peer_upgrade_required" {
			status.UpgradeRequired = appendUniqueStrings(status.UpgradeRequired, p.Node)
		}
		status.Conflicts = appendUniqueStrings(status.Conflicts, p.Conflicts...)
		status.TeamConflicts = appendUniqueStrings(status.TeamConflicts, p.TeamConflicts...)
	}
	status.Peers = peers
	s.statusMu.Lock()
	s.status = status
	s.statusMu.Unlock()
	return peers
}

func (h *Handler) userSyncStatusSnapshot() clusterUserSyncStatus {
	if h == nil {
		return clusterUserSyncStatus{Peers: []userSyncPeerResult{}}
	}
	s := h.ensureUserSync()
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	out := s.status
	out.Peers = append([]userSyncPeerResult(nil), s.status.Peers...)
	if out.Peers == nil {
		out.Peers = []userSyncPeerResult{}
	}
	return out
}

func (h *Handler) ensureUserSync() *clusterUserSync {
	sharedInitMu.Lock()
	defer sharedInitMu.Unlock()
	if h.userSync == nil {
		h.userSync = &clusterUserSync{kick: make(chan struct{}, 1)}
	}
	return h.userSync
}

// scheduleClusterUserSync nudges the background replication loop after a
// local account change. It never blocks the request and is nil-safe in tests.
func (h *Handler) scheduleClusterUserSync() {
	if h == nil || h.isRemote() || h.nodes == nil || h.userStore == nil {
		return
	}
	s := h.ensureUserSync()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (h *Handler) clusterUserSyncLoop(ctx context.Context) {
	s := h.ensureUserSync()
	initial := time.NewTimer(5 * time.Second)
	defer initial.Stop()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-initial.C:
			h.safeSyncClusterUsersOnce(ctx)
		case <-ticker.C:
			h.safeSyncClusterUsersOnce(ctx)
			// Shared-pool changes made by other nodes (migration cleanup,
			// remote deletes) are invisible to this node's ownership
			// registry until a rescan reconciles it.
			ticks++
			if ticks%10 == 0 {
				h.migrateVolumeOwnership()
			}
		case <-s.kick:
			h.safeSyncClusterUsersOnce(ctx)
		}
	}
}

// safeSyncClusterUsersOnce keeps one bad sync cycle from killing the whole
// process (an unhandled goroutine panic terminates Go).
func (h *Handler) safeSyncClusterUsersOnce(ctx context.Context) {
	defer safego.Recover("cluster_user_sync")
	h.syncClusterUsersOnce(ctx)
}

// syncClusterUsersOnce pulls each peer's account state, merges it locally and
// pushes local changes back. Per-node failures are recorded and retried on the
// next cycle; a returning node never overwrites newer local records.
func (h *Handler) syncClusterUsersOnce(ctx context.Context) []userSyncPeerResult {
	if h.isRemote() || h.nodes == nil || h.userStore == nil {
		return nil
	}
	s := h.ensureUserSync()
	s.mu.Lock()
	defer s.mu.Unlock()

	var results []userSyncPeerResult
	for _, n := range h.nodes.List() {
		if n.IsLocal() || n.IsSelf || !n.Enabled || n.Driver() != nodes.BackendLibvirt {
			continue
		}
		if !strings.HasPrefix(n.URI, "qemu+ssh://") {
			continue
		}
		res := userSyncPeerResult{Node: n.Name}
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		snap, err := h.pullRemoteNodeUsers(pctx, n)
		if err != nil {
			cancel()
			res.Error = err.Error()
			slog.Debug("user_sync_pull_failed", "node", n.Name, "err", err)
			results = append(results, res)
			continue
		}
		remote := snap.Records
		sum, err := h.userStore.Merge(remote)
		if err != nil {
			cancel()
			res.Error = err.Error()
			slog.Warn("user_sync_merge_failed", "node", n.Name, "err", err)
			results = append(results, res)
			continue
		}
		res.Applied, res.Deleted, res.Conflicts = sum.Applied, sum.Deleted, sum.Conflicts
		if sum.Applied > 0 || sum.Deleted > 0 {
			slog.Info("user_sync_merged", "node", n.Name, "applied", sum.Applied, "deleted", sum.Deleted)
		}
		needUsersPush := h.userStore.HasUnpushed(remote)
		needTeamsPush := false
		if h.teams != nil {
			teamSum, terr := h.teams.Merge(snap.Teams)
			if terr != nil {
				cancel()
				res.Error = terr.Error()
				slog.Warn("team_sync_merge_failed", "node", n.Name, "err", terr)
				results = append(results, res)
				continue
			}
			res.TeamsApplied, res.TeamsDeleted, res.TeamConflicts = teamSum.Applied, teamSum.Deleted, teamSum.Conflicts
			if teamSum.Applied > 0 || teamSum.Deleted > 0 {
				slog.Info("team_sync_merged", "node", n.Name, "applied", teamSum.Applied, "deleted", teamSum.Deleted)
			}
			needTeamsPush = h.teams.HasUnpushed(snap.Teams)
		}
		usersPending, teamsPending := needUsersPush, needTeamsPush
		if usersPending || teamsPending {
			recordErr := func(err error) {
				if err != nil && res.Error == "" {
					res.Error = err.Error()
				}
			}
			auth, aerr := h.readRemoteNodeAuth(pctx, n, snap)
			if aerr != nil {
				recordErr(aerr)
				slog.Debug("user_sync_auth_failed", "node", n.Name, "err", aerr)
			} else {
				if usersPending {
					payload, merr := json.Marshal(h.userStore.SyncRecords())
					if merr != nil {
						recordErr(merr)
					} else if _, perr := h.postRemoteNodeAPI(pctx, n, auth, "/api/users/sync", payload); perr != nil {
						recordErr(perr)
						slog.Debug("user_sync_push_failed", "node", n.Name, "err", perr)
					} else {
						usersPending = false
					}
				}
				if teamsPending {
					payload, merr := json.Marshal(h.teams.SyncRecords())
					if merr != nil {
						recordErr(merr)
					} else if _, perr := h.postRemoteNodeAPI(pctx, n, auth, "/api/teams/sync", payload); perr != nil {
						recordErr(perr)
						slog.Debug("team_sync_push_failed", "node", n.Name, "err", perr)
					} else {
						teamsPending = false
					}
				}
			}
		}
		res.Pending = usersPending || teamsPending
		cancel()
		results = append(results, res)
	}
	return s.recordStatus(results, time.Now().UTC())
}

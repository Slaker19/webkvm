package api

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"webkvm/internal/teams"
)

// migrateTeams materialises the legacy free-form AllowedGroups lists as
// teams. It only creates teams that do not exist yet: if it merged members
// on every start, removing somebody from a team in the UI would be undone
// at the next restart, because their user record still carries the legacy
// name. Removing a member is therefore permanent in the new model; rolling
// back to an older binary falls back to the legacy list.
func (h *Handler) migrateTeams() {
	if h.userStore == nil || h.teams == nil {
		return
	}
	wanted := make(map[string][]string)
	for _, u := range h.userStore.List() {
		for _, name := range u.AllowedGroups {
			wanted[name] = append(wanted[name], u.Username)
		}
	}
	created := 0
	for name, members := range wanted {
		// A retired name was deleted on purpose: recreating it here would
		// undo the admin's decision on every restart.
		if h.teams.IsRetired(name) {
			continue
		}
		if _, exists := h.teams.Get(name); exists {
			continue
		}
		if err := h.teams.Set(teams.Team{Name: name, Members: members}); err != nil {
			slog.Warn("migrating team", "team", name, "error", err)
			continue
		}
		created++
	}
	slog.Info("team migration complete", "created", created)
	if created > 0 {
		h.scheduleClusterUserSync()
	}
}

// SyncTeams merges a peer node's replicated teams snapshot (admin only; the
// cluster sync loop authenticates with a local admin JWT).
func (h *Handler) SyncTeams(w http.ResponseWriter, r *http.Request) {
	if h.teams == nil {
		jsonErr(w, http.StatusServiceUnavailable, "teams unavailable")
		return
	}
	var records []teams.Team
	if err := decodeBody(r, &records); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	sum, err := h.teams.Merge(records)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if h.audit != nil && (sum.Applied > 0 || sum.Deleted > 0) {
		h.audit.Log(auditFor(r, "team.sync", "teams", map[string]any{
			"applied": sum.Applied, "deleted": sum.Deleted, "conflicts": len(sum.Conflicts),
		}))
	}
	jsonResp(w, http.StatusOK, sum)
}

// PromoteTeams stamps selected local teams or tombstones with a newer
// revision to resolve legacy sync conflicts in favour of this node.
func (h *Handler) PromoteTeams(w http.ResponseWriter, r *http.Request) {
	if h.teams == nil {
		jsonErr(w, http.StatusServiceUnavailable, "teams unavailable")
		return
	}
	var req struct {
		Names []string `json:"names"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	n, err := h.teams.Promote(req.Names)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if h.audit != nil && n > 0 {
		h.audit.Log(auditFor(r, "team.sync_promote", "teams", map[string]any{"count": n, "names": req.Names}))
	}
	if n > 0 {
		h.scheduleClusterUserSync()
	}
	jsonResp(w, http.StatusOK, map[string]any{"promoted": n})
}

func (h *Handler) ListTeams(w http.ResponseWriter, r *http.Request) {
	if h.teams == nil {
		jsonErr(w, http.StatusServiceUnavailable, "teams unavailable")
		return
	}
	list := h.teams.List()
	for i := range list {
		list[i].Description = ""
	}
	jsonResp(w, http.StatusOK, list)
}

func validTeamName(name string) bool {
	return name != "" && name == strings.TrimSpace(name) && !strings.Contains(name, "..") && !strings.ContainsAny(name, `/\`)
}

func (h *Handler) PutTeam(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if !validTeamName(name) {
		jsonErr(w, http.StatusBadRequest, "invalid team name")
		return
	}
	var req struct {
		Members     []string `json:"members"`
		Description string   `json:"description"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if h.teams == nil || h.userStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "teams unavailable")
		return
	}
	for _, member := range req.Members {
		if _, err := h.userStore.Get(member); err != nil {
			jsonErr(w, http.StatusBadRequest, "unknown team member")
			return
		}
	}
	t := teams.Team{Name: name, Members: req.Members, Description: req.Description}
	if err := h.teams.Set(t); err != nil {
		jsonErr(w, http.StatusInternalServerError, "could not save team")
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "team.update", name, nil))
	}
	h.scheduleClusterUserSync()
	jsonResp(w, http.StatusOK, t)
}

func (h *Handler) DeleteTeam(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if !validTeamName(name) {
		jsonErr(w, http.StatusBadRequest, "invalid team name")
		return
	}
	if h.teams == nil {
		jsonErr(w, http.StatusServiceUnavailable, "teams unavailable")
		return
	}
	if err := h.teams.Delete(name); err != nil {
		jsonErr(w, http.StatusInternalServerError, "could not delete team")
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "team.delete", name, nil))
	}
	h.scheduleClusterUserSync()
	jsonResp(w, http.StatusOK, map[string]string{"status": "ok"})
}

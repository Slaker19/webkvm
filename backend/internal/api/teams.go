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
	jsonResp(w, http.StatusOK, map[string]string{"status": "ok"})
}

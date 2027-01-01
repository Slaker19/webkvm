package api

import (
	"errors"
	"net/http"
	"slices"

	"webkvm/internal/audit"
	"webkvm/internal/auth"
	"webkvm/internal/models"

	"github.com/go-chi/chi/v5"
)

func (h *Handler) ListUsers(w http.ResponseWriter, r *http.Request) {
	jsonResp(w, http.StatusOK, h.userStore.List())
}

func (h *Handler) CreateUser(w http.ResponseWriter, r *http.Request) {
	var req models.CreateUserRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u, err := h.userStore.Create(req)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	user, role, ip := audit.FromRequest(r)
	h.audit.Log(audit.Entry{
		User: user, Role: role, IP: ip, Action: "user.create", Resource: u.Username,
	})
	h.scheduleClusterUserSync()
	jsonResp(w, http.StatusCreated, u.ToResponse())
}

// SyncUsers merges a peer node's replicated user snapshot (admin only; the
// cluster CLI uses zero-token local admin auth).
func (h *Handler) SyncUsers(w http.ResponseWriter, r *http.Request) {
	if h.userStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	var records []models.User
	if err := decodeBody(r, &records); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	sum, err := h.userStore.Merge(records)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if h.audit != nil && (sum.Applied > 0 || sum.Deleted > 0) {
		user, role, ip := audit.FromRequest(r)
		h.audit.Log(audit.Entry{
			User: user, Role: role, IP: ip, Action: "user.sync", Resource: "users",
			Detail: map[string]any{"applied": sum.Applied, "deleted": sum.Deleted, "conflicts": len(sum.Conflicts)},
		})
	}
	jsonResp(w, http.StatusOK, sum)
}

// PromoteUsers stamps selected local accounts with a newer revision so the
// administrator can choose this node's side of an existing sync conflict.
func (h *Handler) PromoteUsers(w http.ResponseWriter, r *http.Request) {
	if h.userStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	var req struct {
		Usernames []string `json:"usernames"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	n, err := h.userStore.Promote(req.Usernames)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if h.audit != nil && n > 0 {
		user, role, ip := audit.FromRequest(r)
		h.audit.Log(audit.Entry{
			User: user, Role: role, IP: ip, Action: "user.sync_promote", Resource: "users",
			Detail: map[string]any{"count": n, "usernames": req.Usernames},
		})
	}
	if n > 0 {
		h.scheduleClusterUserSync()
	}
	jsonResp(w, http.StatusOK, map[string]any{"promoted": n})
}

// SyncUsersNow runs one outbound sync cycle against all peers (admin only).
func (h *Handler) SyncUsersNow(w http.ResponseWriter, r *http.Request) {
	results := h.syncClusterUsersOnce(r.Context())
	if results == nil {
		results = []userSyncPeerResult{}
	}
	jsonResp(w, http.StatusOK, map[string]any{"synced": results})
}

// SyncUsersStatus reports the outcome of the last account/team replication
// cycle, including peers that still reject the sync endpoint (0.1.22 returns
// HTTP 405) and local records waiting to be pushed.
func (h *Handler) SyncUsersStatus(w http.ResponseWriter, r *http.Request) {
	jsonResp(w, http.StatusOK, h.userSyncStatusSnapshot())
}

// ImportUser creates a missing account carried by a VM migration from
// another node. Existing local accounts are never overwritten.
func (h *Handler) ImportUser(w http.ResponseWriter, r *http.Request) {
	if h.userStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	var rec models.User
	if err := decodeBody(r, &rec); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	created, err := h.userStore.Import(rec)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	user, role, ip := audit.FromRequest(r)
	h.audit.Log(audit.Entry{
		User: user, Role: role, IP: ip, Action: "user.import", Resource: rec.Username,
		Detail: map[string]any{"created": created},
	})
	// The migrated VM is already defined here; re-register disk ownership
	// from its metadata (the volume registry is local per node).
	if h.compute != nil {
		go h.migrateVolumeOwnership()
	}
	h.scheduleClusterUserSync()
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	jsonResp(w, status, map[string]any{"username": rec.Username, "created": created})
}

func (h *Handler) UpdateUser(w http.ResponseWriter, r *http.Request) {
	username := chi.URLParam(r, "username")
	var req models.UpdateUserRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u, err := h.userStore.Update(username, req)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	user, role, ip := audit.FromRequest(r)
	h.audit.Log(audit.Entry{
		User: user, Role: role, IP: ip, Action: "user.update", Resource: username,
	})
	h.scheduleClusterUserSync()
	jsonResp(w, http.StatusOK, u.ToResponse())
}

func (h *Handler) DeleteUser(w http.ResponseWriter, r *http.Request) {
	username := chi.URLParam(r, "username")
	caller, _, _ := audit.FromRequest(r)
	if err := h.userStore.Delete(username, caller); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	user, role, ip := audit.FromRequest(r)
	h.audit.Log(audit.Entry{
		User: user, Role: role, IP: ip, Action: "user.delete", Resource: username,
	})
	h.scheduleClusterUserSync()
	jsonResp(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// RevokeUserSessions forces every token currently held by `username` to be
// rejected on its next request (see models.User.SessionEpoch and
// auth.SessionEnforcer) — a real "log out everywhere" for another user,
// as opposed to auth.Manager.Revoke, which can only invalidate a token
// the caller already holds. Self-targeting is refused by the store (an
// epoch counter can't distinguish "this browser tab" from "my other
// sessions" — see user.Store.BumpSessionEpoch).
func (h *Handler) RevokeUserSessions(w http.ResponseWriter, r *http.Request) {
	username := chi.URLParam(r, "username")
	caller, _, _ := audit.FromRequest(r)
	epoch, err := h.userStore.BumpSessionEpoch(username, caller)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	user, role, ip := audit.FromRequest(r)
	h.audit.Log(audit.Entry{
		User: user, Role: role, IP: ip, Action: "user.revoke_sessions", Resource: username,
	})
	h.scheduleClusterUserSync()
	jsonResp(w, http.StatusOK, map[string]interface{}{"status": "revoked", "session_epoch": epoch})
}

// UpdateMyPreferences changes the console preferences of the calling account.
func (h *Handler) UpdateMyPreferences(w http.ResponseWriter, r *http.Request) {
	caller, _, _ := audit.FromRequest(r)
	if caller == "" {
		jsonErr(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var req models.UpdateMyPreferencesRequest
	if err := decodeBody(r, &req); err != nil || req.ConsoleKeyboard == nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	layout := *req.ConsoleKeyboard
	if layout != "" && !slices.Contains(models.ConsoleKeyboards, layout) {
		jsonErr(w, http.StatusBadRequest, "unknown keyboard layout")
		return
	}
	if err := h.userStore.SetConsoleKeyboard(caller, layout); err != nil {
		if errors.Is(err, models.ErrUserNotFound) {
			jsonErr(w, http.StatusNotFound, err.Error())
			return
		}
		jsonErr(w, http.StatusInternalServerError, "could not save the preferences")
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"console_keyboard": layout})
}

// ChangeMyPassword lets the authenticated user change their own password.
func (h *Handler) ChangeMyPassword(w http.ResponseWriter, r *http.Request) {
	caller, _, _ := audit.FromRequest(r)
	if caller == "" {
		jsonErr(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var req models.ChangeMyPasswordRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.OldPassword == "" || req.NewPassword == "" {
		jsonErr(w, http.StatusBadRequest, "old_password and new_password are required")
		return
	}
	if err := h.userStore.ChangePassword(caller, req.OldPassword, req.NewPassword); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	user, role, ip := audit.FromRequest(r)
	h.audit.Log(audit.Entry{
		User: user, Role: role, IP: ip, Action: "user.change_password", Resource: caller,
	})
	h.scheduleClusterUserSync()
	// The epoch moved, so the caller's own token is now stale. Re-issue
	// one (and the cookie) so this session stays logged in while every
	// other session is closed.
	u, err := h.userStore.Get(caller)
	if err != nil {
		jsonResp(w, http.StatusOK, map[string]string{"status": "password changed"})
		return
	}
	newToken, newExp, err := h.auth.GenerateTokenWithMustChange(u.Username, u.Role, u.MustChangePassword, u.SessionEpoch)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "password changed but failed to issue a new token; please log in again")
		return
	}
	if old := extractBearer(r); old != "" {
		_ = h.auth.Revoke(old)
	} else if old := auth.SessionToken(r); old != "" {
		_ = h.auth.Revoke(old)
	}
	csrf := auth.CSRFValue(r)
	if csrf == "" {
		if v, cerr := auth.NewCSRFValue(); cerr == nil {
			csrf = v
		}
	}
	auth.SetSessionCookie(w, newToken, h.auth.SecureCookies(), int(h.auth.TokenTTL().Seconds()))
	if csrf != "" {
		auth.SetCSRFCookie(w, csrf, h.auth.SecureCookies(), int(h.auth.TokenTTL().Seconds()))
	}
	jsonResp(w, http.StatusOK, map[string]any{
		"status":     "password changed",
		"expires_at": newExp,
		"csrf":       csrf,
	})
}

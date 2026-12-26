package api

import (
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"webkvm/internal/auth"
	"webkvm/internal/safego"
)

// sessionWatchInterval bounds how long an open stream outlives a change to
// its account. Console access also depends on current VM metadata.
var sessionWatchInterval = 5 * time.Second

// watchSession calls onInvalid once if the caller's account is deleted,
// disabled, revoked or changes role while a long-lived connection is open.
//
// The auth middleware settles identity when a request starts. Consoles and
// the event stream stay open for hours, so without this they would keep the
// rights the account had when they connected. The caller must defer stop.
func (h *Handler) watchSession(r *http.Request, onInvalid func()) (stop func()) {
	username := r.Header.Get(auth.HeaderUser)
	if h.userStore == nil || username == "" {
		return func() {}
	}
	role := r.Header.Get(auth.HeaderRole)
	epoch, _ := strconv.Atoi(r.Header.Get(auth.HeaderTokenEpoch))

	target, mixed := r.Context().Value(consoleVMKey{}).(consoleVM)
	if !mixed {
		target = h.consoleVM(r)
	}
	access := func() bool {
		if target.id == "" || role == "admin" {
			return true
		}
		if !mixed {
			return h.requireVMAccess(r, target.id) == nil
		}
		meta, err := target.backend.GetVMMeta(target.id)
		return err == nil && h.canAccessConsoleVM(username, meta)
	}
	done := make(chan struct{})
	ticker := time.NewTicker(sessionWatchInterval)
	go func() {
		defer safego.Recover("session_watch")
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				// A failed lookup means the account is gone.
				u, err := h.userStore.Get(username)
				if err == nil && u.Active && u.Role == role && u.SessionEpoch == epoch && auth.StreamCredentialActive(r) && access() {
					continue
				}
				slog.Info("stream_closed_session_changed", "user", username, "path", r.URL.Path)
				onInvalid()
				return
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(done) }) }
}

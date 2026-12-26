package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"webkvm/internal/auth"
	"webkvm/internal/events"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

func fastSessionWatch(t *testing.T) {
	t.Helper()
	old := sessionWatchInterval
	sessionWatchInterval = 5 * time.Millisecond
	t.Cleanup(func() { sessionWatchInterval = old })
}

func streamRequest(t *testing.T, users *user.Store, username string) *http.Request {
	t.Helper()
	u, err := users.Get(username)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(t.Context())
	r.Header.Set(auth.HeaderUser, username)
	r.Header.Set(auth.HeaderRole, u.Role)
	r.Header.Set(auth.HeaderTokenEpoch, strconv.Itoa(u.SessionEpoch))
	return r
}

func TestEventsSSE_EndsWhenTheAccountChanges(t *testing.T) {
	viewer, inactive := models.RoleViewer, false
	for name, change := range map[string]func(*user.Store) error{
		"demoted": func(s *user.Store) error {
			_, err := s.Update("op", models.UpdateUserRequest{Role: &viewer})
			return err
		},
		"disabled": func(s *user.Store) error {
			_, err := s.Update("op", models.UpdateUserRequest{Active: &inactive})
			return err
		},
		"revoked": func(s *user.Store) error {
			_, err := s.BumpSessionEpoch("op", "someone-else")
			return err
		},
		"deleted": func(s *user.Store) error { return s.Delete("op", "someone-else") },
	} {
		t.Run(name, func(t *testing.T) {
			_, users := setupSchedHandler(t, &fakeSchedBackend{}, nil)
			fastSessionWatch(t)
			hub := events.NewHub()
			defer hub.Close()
			h := &Handler{hub: hub, userStore: users}
			done := make(chan struct{})
			req := streamRequest(t, users, "op")
			go func() {
				defer close(done)
				h.EventsSSE(httptest.NewRecorder(), req)
			}()

			select {
			case <-done:
				t.Fatal("stream ended while the account was unchanged")
			case <-time.After(60 * time.Millisecond):
			}
			if err := change(users); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("stream still open after the account changed")
			}
		})
	}
}

func TestWatchSessionStops(t *testing.T) {
	_, users := setupSchedHandler(t, &fakeSchedBackend{}, nil)
	fastSessionWatch(t)
	h := &Handler{userStore: users}
	called := make(chan struct{}, 1)
	stop := h.watchSession(streamRequest(t, users, "op"), func() { called <- struct{}{} })
	stop()
	stop() // idempotent
	time.Sleep(20 * time.Millisecond)
	if _, err := users.BumpSessionEpoch("op", "someone-else"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-called:
		t.Fatal("watch fired after stop")
	case <-time.After(40 * time.Millisecond):
	}
}

func TestWatchSessionRechecksConsoleOwner(t *testing.T) {
	be := &fakeSchedBackend{owner: "another-user"}
	h, users := setupSchedHandler(t, be, nil)
	fastSessionWatch(t)
	r := streamRequest(t, users, "op")
	r = r.WithContext(context.WithValue(r.Context(), consoleVMKey{}, consoleVM{backend: be, id: "vm"}))
	closed := make(chan struct{})
	defer h.watchSession(r, func() { close(closed) })()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("console remained open after losing access")
	}
}

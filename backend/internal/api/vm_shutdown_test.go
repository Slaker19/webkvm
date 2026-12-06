package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/audit"
	"webkvm/internal/compute"
	"webkvm/internal/models"
)

type shutdownTestBackend struct {
	compute.Backend
	shutdownErr error
	stateErr    error
	states      []models.VMState
	reads       int
	beforeRead  func()
}

func (b *shutdownTestBackend) ShutdownDomain(string) error { return b.shutdownErr }

func (b *shutdownTestBackend) GetDomain(string) (models.VM, error) {
	if b.beforeRead != nil {
		b.beforeRead()
	}
	state := b.states[min(b.reads, len(b.states)-1)]
	b.reads++
	return models.VM{State: state}, b.stateErr
}

func TestShutdownVMConfirmation(t *testing.T) {
	unconfirmed := map[string]any{"confirmed": false}
	requested := map[string]any{"status": "shutdown_requested", "confirmed": false}
	confirmed := map[string]any{"status": "shutdown"}
	for _, tc := range []struct {
		name       string
		backend    shutdownTestBackend
		timeout    time.Duration
		wantCode   int
		wantBody   map[string]any
		wantDetail map[string]any
		wantReads  int
		cancelRead bool
	}{
		{
			name:     "immediate",
			backend:  shutdownTestBackend{states: []models.VMState{models.VMStateShutoff}},
			wantCode: http.StatusOK, wantBody: confirmed, wantReads: 1,
		},
		{
			name:     "after poll",
			backend:  shutdownTestBackend{states: []models.VMState{models.VMStateRunning, models.VMStateShutoff}},
			timeout:  time.Second,
			wantCode: http.StatusOK, wantBody: confirmed, wantReads: 2,
		},
		{
			name:     "timeout",
			backend:  shutdownTestBackend{states: []models.VMState{models.VMStateRunning}},
			timeout:  750 * time.Millisecond,
			wantCode: http.StatusAccepted, wantBody: requested, wantDetail: unconfirmed, wantReads: 2,
		},
		{
			name:     "state error",
			backend:  shutdownTestBackend{states: []models.VMState{models.VMStateShutoff}, stateErr: errors.New("state unavailable")},
			wantCode: http.StatusAccepted, wantBody: requested, wantDetail: unconfirmed, wantReads: 1,
		},
		{
			name:     "request canceled during state read",
			backend:  shutdownTestBackend{states: []models.VMState{models.VMStateShutoff}},
			wantCode: http.StatusAccepted, wantBody: requested, wantDetail: unconfirmed, wantReads: 1,
			cancelRead: true,
		},
		{
			name:     "shutdown error",
			backend:  shutdownTestBackend{shutdownErr: compute.ErrDomainNotRunning},
			wantCode: http.StatusConflict, wantBody: map[string]any{"error": compute.ErrDomainNotRunning.Error()},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger, err := audit.New(filepath.Join(t.TempDir(), "audit.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := logger.Close(); err != nil {
					t.Error(err)
				}
			})
			h := &Handler{compute: &tc.backend, audit: logger}
			router := chi.NewRouter()
			handler := h.ShutdownVM
			if tc.timeout != 0 {
				handler = func(w http.ResponseWriter, r *http.Request) {
					h.shutdownVM(w, r, tc.timeout)
				}
			}
			router.Post("/vms/{id}/shutdown", handler)
			req := httptest.NewRequest(http.MethodPost, "/vms/web/shutdown", nil)
			req.Header.Set("X-User", "tester")
			req.Header.Set("X-Role", models.RoleAdmin)
			rec := httptest.NewRecorder()
			synctest.Test(t, func(t *testing.T) {
				if tc.cancelRead {
					ctx, cancel := context.WithCancel(req.Context())
					defer cancel()
					unblock := make(chan struct{})
					defer close(unblock)
					tc.backend.beforeRead = func() {
						cancel()
						<-unblock
					}
					req = req.WithContext(ctx)
				}
				started := time.Now()
				router.ServeHTTP(rec, req)
				if tc.name == "timeout" && time.Since(started) != tc.timeout {
					t.Errorf("confirmation took %s, want %s", time.Since(started), tc.timeout)
				}
			})
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.wantCode || !reflect.DeepEqual(body, tc.wantBody) {
				t.Fatalf("response = %d %v, want %d %v", rec.Code, body, tc.wantCode, tc.wantBody)
			}
			if tc.backend.reads != tc.wantReads {
				t.Errorf("state reads = %d, want %d", tc.backend.reads, tc.wantReads)
			}
			rows, _, err := logger.List(audit.ListOptions{}, 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			if tc.backend.shutdownErr != nil {
				if len(rows) != 0 {
					t.Fatalf("audit rows = %+v, want none", rows)
				}
				return
			}
			if len(rows) != 1 || rows[0].Action != "vm.shutdown" || rows[0].Resource != "web" ||
				!reflect.DeepEqual(rows[0].Detail, tc.wantDetail) {
				t.Fatalf("audit rows = %+v, want vm.shutdown on web with detail %v", rows, tc.wantDetail)
			}
		})
	}
}

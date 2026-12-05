package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/ha"
	"webkvm/internal/sysutil"
)

// C1: a move onto a node without an approved pcsd identity is refused with
// 409 pcsd_pin_missing, and no pcs or pacemaker command that changes the
// cluster runs. The check happens in the API before MoveWorkload.
func TestMoveHAWorkloadRefusesUnapprovedTargetBeforePCS(t *testing.T) {
	h, _, _ := haTestHandler(t)
	// The real identity check, not the test default set by haTestHandler.
	nodeIdentityApproved = func(h *Handler, node string, states map[string]string) bool {
		return states[node] == ha.IdentityApproved
	}

	var mu sync.Mutex
	var calls []string
	runner := &sysutil.MockCommandRunner{Handler: func(_ context.Context, name string, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
		return nil, nil
	}}
	prev := sysutil.DefaultRunner
	sysutil.DefaultRunner = runner
	t.Cleanup(func() { sysutil.DefaultRunner = prev })

	req := httptest.NewRequest(http.MethodPost, "/api/ha/workloads/kvm/web/move", strings.NewReader(`{"node":"n2"}`))
	req.Header.Set("Content-Type", "application/json")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("kind", "kvm")
	rctx.URLParams.Add("name", "web")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rec := httptest.NewRecorder()

	h.MoveHAWorkload(rec, req)

	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), ha.CodePCSPinMissing) {
		t.Fatalf("status=%d body=%s, want 409 %s", rec.Code, rec.Body.String(), ha.CodePCSPinMissing)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, c := range calls {
		if strings.Contains(c, "resource move") || strings.Contains(c, "resource clear") || strings.Contains(c, "pcs node") {
			t.Fatalf("cluster-changing command ran after refusal: %q (all: %v)", c, calls)
		}
	}
}

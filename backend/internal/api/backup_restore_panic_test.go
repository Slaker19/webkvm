package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"webkvm/internal/backupstore"
)

func TestRestorePanicMarksJobError(t *testing.T) {
	dir := t.TempDir()
	store, err := backupstore.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.CreateTargetOpts("test", dir, backupstore.TargetLocal, "all", nil, backupstore.TargetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// A missing configuration deliberately panics inside the restore goroutine.
	h := &Handler{backupStore: store}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"run":"20260101T000000.000000000Z-abcdef"}`))
	ctx := chi.NewRouteContext()
	ctx.URLParams.Add("id", target.ID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, ctx))
	rec := httptest.NewRecorder()
	h.RestoreBackup(rec, req)
	var response struct {
		JobID string `json:"job_id"`
	}
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.JobID == "" {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		job, ok := store.GetJob(response.JobID)
		if ok && job.Status == "error" {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("job remains %+v", job)
		case <-tick.C:
		}
	}
}

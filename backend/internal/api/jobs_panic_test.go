package api

import (
	"testing"
	"time"
)

func TestSubmitJobPanicMarksError(t *testing.T) {
	job := submitJob("test", "panic", func() (any, error) {
		panic("test panic")
	})
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		jobsMu.RLock()
		status := isoJobs[job.ID].Status
		jobsMu.RUnlock()
		if status == "error" {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("job remains %q", status)
		case <-tick.C:
		}
	}
}

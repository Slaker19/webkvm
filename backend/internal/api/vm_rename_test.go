package api

import (
	"testing"
	"time"

	"webkvm/internal/backupstore"
	"webkvm/internal/metrics"
	"webkvm/internal/models"
	"webkvm/internal/vmsched"
)

// The ID of a container is its name. What the server keeps for it goes along, and
// nothing stays for the next container with the old name.
func TestMoveInstanceState(t *testing.T) {
	dir := t.TempDir()
	backups, err := backupstore.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	target, err := backups.CreateTarget("nightly", t.TempDir(), backupstore.TargetLocal, "include", []string{"old", "other"})
	if err != nil {
		t.Fatal(err)
	}
	sched := vmsched.NewStore(dir)
	h := &Handler{
		backupStore:  backups,
		vmSchedStore: sched,
		alerter:      metrics.NewAlertEngine(dir, nil, nil),
		metricHist:   metrics.NewWorkloadTimeSeriesStore(dir),
	}
	if err := sched.Set(h.schedScope(), "old", vmsched.Schedule{StartCron: "0 8 * * *"}); err != nil {
		t.Fatal(err)
	}
	rule := metrics.AlertRule{ID: "r1", VMID: "old", Metric: "cpu", Threshold: 90, Enabled: true}
	if err := h.alerter.SetRules("old", []metrics.AlertRule{rule}); err != nil {
		t.Fatal(err)
	}
	h.metricHist.RecordWorkload("incus", "old", time.Now().Add(-10*time.Minute), models.VMMetrics{
		CPU: models.MetricsSeries{Points: []models.MetricsSample{{V: 50}}},
	})
	if err := h.metricHist.Flush(); err != nil {
		t.Fatal(err)
	}

	h.moveInstanceState("incus", "old", "new")

	points := func(id string) int {
		m, err := h.metricHist.WorkloadHistory("incus", id, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return len(m.CPU.Points)
	}
	if got, _ := backups.GetTarget(target.ID); got.VMIDs[0] != "new" || got.VMIDs[1] != "other" {
		t.Errorf("backup target: %v", got.VMIDs)
	}
	if sched.Get(h.schedScope(), "new").StartCron != "0 8 * * *" || sched.Get(h.schedScope(), "old").Enabled() {
		t.Error("the schedule did not move")
	}
	if len(h.alerter.RulesFor("new")) != 1 || len(h.alerter.RulesFor("old")) != 0 {
		t.Error("the alert rules did not move")
	}
	if points("new") != 1 || points("old") != 0 {
		t.Errorf("history: new %d, old %d", points("new"), points("old"))
	}
}

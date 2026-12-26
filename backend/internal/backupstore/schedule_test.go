package backupstore

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webkvm/internal/models"
)

func scheduleRunner(t *testing.T) (*Runner, Schedule) {
	t.Helper()
	dir := t.TempDir()
	store := newRetentionTestStore(t, dir)
	target, err := store.CreateTarget("local", filepath.Join(t.TempDir(), "backup"), TargetLocal, "all", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := NewRunnerWithConfig(store, dir, func() BackupConfig { return BackupConfig{} }, stubVMSource([]models.VM{}), nil, nil, nil, discardLogger())
	sc, err := store.CreateSchedule("nightly", "0 3 * * *", target.ID)
	if err != nil {
		t.Fatal(err)
	}
	return r, sc
}

// From the first release until 0.1.24 the entry looked for a target with the
// ID of the schedule and dropped the error: no scheduled backup ever ran.
func TestCronEntryBacksUpToTheTargetOfTheSchedule(t *testing.T) {
	r, sc := scheduleRunner(t)
	r.Reload()
	t.Cleanup(func() { r.cron.Stop() })
	entries := r.cron.Entries()
	if len(entries) != 1 {
		t.Fatalf("entries: %+v", entries)
	}
	entries[0].Job.Run()
	jobs := r.store.ListJobs(0)
	if len(jobs) != 1 || jobs[0].Status != "success" || jobs[0].TargetID != sc.TargetID || jobs[0].ScheduleID != sc.ID {
		t.Fatalf("jobs: %+v", jobs)
	}
	if got, _ := r.store.GetSchedule(sc.ID); got.LastStatus != "success" || got.LastRunAt.IsZero() {
		t.Errorf("schedule: %+v", got)
	}
}

func TestScheduledBackupThatCannotStartIsReported(t *testing.T) {
	r, sc := scheduleRunner(t)
	var alerts []string
	r.SetAlertFunc(func(level, _, message string) { alerts = append(alerts, level+": "+message) })
	off := false
	if _, err := r.store.UpdateTarget(sc.TargetID, nil, nil, nil, nil, nil, &off, nil); err != nil {
		t.Fatal(err)
	}
	r.fire(sc.ID)
	if got, _ := r.store.GetSchedule(sc.ID); got.LastStatus != "error" || got.LastError == "" {
		t.Errorf("schedule: %+v", got)
	}
	if len(alerts) != 1 || !strings.HasPrefix(alerts[0], "error: ") || !strings.Contains(alerts[0], "nightly") {
		t.Errorf("alerts: %q", alerts)
	}
}

func TestScheduleDoesNotPileUpNorBlockEdits(t *testing.T) {
	r, sc := scheduleRunner(t)
	r.mu.Lock() // a long backup is running
	done := make(chan struct{})
	go func() { r.fire(sc.ID); close(done) }()
	for len(r.store.ListJobs(0)) == 0 {
		time.Sleep(time.Millisecond)
	}
	r.fire(sc.ID)
	r.fire(sc.ID)
	r.Reload()
	if n := len(r.store.ListJobs(0)); n != 1 {
		t.Errorf("%d runs waiting", n)
	}
	r.mu.Unlock()
	<-done
	r.fire(sc.ID)
	if n := len(r.store.ListJobs(0)); n != 2 {
		t.Errorf("%d runs, want 2", n)
	}
	r.cron.Stop()
}

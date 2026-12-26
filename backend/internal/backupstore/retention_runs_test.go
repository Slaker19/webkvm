package backupstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webkvm/internal/models"
)

// retentionFixture backs up one VM and, with a second ID, one that is not there:
// every run is then partial.
func retentionFixture(t *testing.T, policy RetentionPolicy, ids ...string) (*Runner, Target) {
	t.Helper()
	disk := filepath.Join(t.TempDir(), "alpha.raw")
	if err := os.WriteFile(disk, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	vms := []models.VM{{ID: "alpha", Disks: []models.DiskInfo{{Device: "disk", Source: disk}}}}
	r, tgt := regressionRun(t, vms, func(string) (string, error) {
		return "<domain><name>alpha</name><devices><disk type='file' device='disk'><source file='" + disk + "'/></disk></devices></domain>", nil
	}, ids...)
	tgt.Retention = policy
	return r, tgt
}

// runDaysAgo makes a backup and dates its files.
func runDaysAgo(t *testing.T, r *Runner, tgt Target, days int) Job {
	t.Helper()
	// Keep automatic pruning off while building a dated history.
	target := r.store.targets[tgt.ID]
	target.Retention = RetentionPolicy{}
	job, err := r.RunOnce(context.Background(), tgt.ID, "")
	target.Retention = tgt.Retention
	if len(target.VMIDs) > 1 {
		if err == nil || job.Outcome != "partial" {
			t.Fatalf("expected partial run: %+v", job)
		}
	} else if err != nil || job.Status != "success" {
		t.Fatalf("run = %+v", job)
	}
	at := time.Now().AddDate(0, 0, -days)
	for _, f := range runFiles(t, tgt, job.RunSuffix) {
		if err := os.Chtimes(f, at, at); err != nil {
			t.Fatal(err)
		}
	}
	return job
}

func runFiles(t *testing.T, tgt Target, suffix string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(tgt.Path, "webkvm-*"+suffix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestRetentionCountsPartialRuns(t *testing.T) {
	r, tgt := retentionFixture(t, RetentionPolicy{KeepLast: 2}, "alpha")
	good := runDaysAgo(t, r, tgt, 30)
	r.store.targets[tgt.ID].VMIDs = []string{"alpha", "gone"}
	var partial []Job
	for days := 9; days > 0; days-- {
		partial = append(partial, runDaysAgo(t, r, tgt, days))
	}
	if n, err := ApplyRetention(r.store, tgt); err != nil || n != 7 {
		t.Fatalf("removed %d, %v; want 7", n, err)
	}
	if len(runFiles(t, tgt, good.RunSuffix)) == 0 {
		t.Fatal("the last complete run was deleted")
	}
	for i, job := range partial {
		if left := len(runFiles(t, tgt, job.RunSuffix)) > 0; left != (i >= 7) {
			t.Errorf("partial run %d: left = %v", i, left)
		}
	}
}

func TestRetentionKeepsTheLastCopyOfEachVM(t *testing.T) {
	const old, mid, last = "20260101T000000.000000000Z-aaaaaa", "20260102T000000.000000000Z-bbbbbb", "20260103T000000.000000000Z-cccccc"
	day := func(n int) time.Time { return time.Date(2026, 1, n, 0, 0, 0, 0, time.UTC) }
	runs := []retentionRun{{Suffix: old, NewestTime: day(1)}, {Suffix: mid, NewestTime: day(2)}, {Suffix: last, NewestTime: day(3)}}
	files := []BackupFile{
		{Filename: "webkvm-h-" + old + "-web.tar.zst"}, {Filename: "webkvm-h-" + old + "-db.tar.zst"},
		{Filename: "webkvm-h-" + mid + "-web.tar.zst"},
		{Filename: "webkvm-h-" + last + "-web.tar.zst"},
	}
	keep := decideGroup(RetentionPolicy{KeepLast: 1}, day(3), runs, map[string]bool{old: true, mid: true, last: true}, files)
	if !keep[old] || keep[mid] || !keep[last] {
		t.Fatalf("keep = %v; want the newest run and the only one with db", keep)
	}
}

func TestRetentionNeverDeletesTheOnlyRun(t *testing.T) {
	r, tgt := retentionFixture(t, RetentionPolicy{KeepDays: 7}, "alpha")
	runDaysAgo(t, r, tgt, 40)
	last := runDaysAgo(t, r, tgt, 30)
	r.store.targets[tgt.ID].Enabled = false
	if n, err := sweepRetention(r.store, discardLogger()); err != nil || n != 0 {
		t.Fatalf("paused target: removed %d, %v", n, err)
	}
	r.store.targets[tgt.ID].Enabled = true
	if n, err := sweepRetention(r.store, discardLogger()); err != nil || n != 1 {
		t.Fatalf("removed %d, %v; want 1", n, err)
	}
	if len(runFiles(t, tgt, last.RunSuffix)) == 0 {
		t.Fatal("the newest run was deleted")
	}
}

func TestRunInUseIsNotDeleted(t *testing.T) {
	r, tgt := retentionFixture(t, RetentionPolicy{KeepLast: 1}, "alpha")
	first := runDaysAgo(t, r, tgt, 2)
	runDaysAgo(t, r, tgt, 1)
	name := filepath.Base(runFiles(t, tgt, first.RunSuffix)[0])
	var release []func()
	for range 2 {
		done, err := r.store.UseRun(tgt.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		release = append(release, done)
	}
	for _, done := range release {
		if n, err := ApplyRetention(r.store, tgt); err != nil || n != 0 {
			t.Fatalf("in use: removed %d, %v", n, err)
		}
		if _, err := r.store.RemoveBackupRun(tgt, first.RunSuffix); !errors.Is(err, ErrTargetBusy) {
			t.Fatalf("RemoveBackupRun = %v", err)
		}
		if err := r.store.RemoveBackupFile(tgt, name); !errors.Is(err, ErrTargetBusy) {
			t.Fatalf("RemoveBackupFile = %v", err)
		}
		done()
		done() // no second effect
	}
	done, err := r.store.claimRun(tgt.ID, first.RunSuffix)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.UseRun(tgt.ID, name); !errors.Is(err, ErrTargetBusy) {
		t.Fatalf("UseRun of a run being deleted = %v", err)
	}
	done()
	if n, err := ApplyRetention(r.store, tgt); err != nil || n != 1 {
		t.Fatalf("free: removed %d, %v", n, err)
	}
	if len(r.store.runUse) != 0 {
		t.Fatalf("left in use: %v", r.store.runUse)
	}
}

// An incremental run that failed halfway leaves disks that no chain knows.
func TestRetentionGoesOnAfterAFailedIncremental(t *testing.T) {
	r, tgt := retentionFixture(t, RetentionPolicy{KeepLast: 1}, "alpha")
	runDaysAgo(t, r, tgt, 3)
	runDaysAgo(t, r, tgt, 1)
	at := time.Now().UTC().AddDate(0, 0, -2)
	suffix := at.Format("20060102T150405.000000000Z") + "-abcdef"
	if err := r.store.recordRunScope(tgt.ID, suffix, ""); err != nil {
		t.Fatal(err)
	}
	job, err := r.store.RecordJob(Job{TargetID: tgt.ID, Mode: "incremental", Status: "running", RunSuffix: suffix, StartedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(tgt.Path, "webkvm-h-"+suffix+"-alpha-vda.qcow2")
	if err := os.WriteFile(disk, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := ApplyRetention(r.store, tgt); err == nil || n != 0 {
		t.Fatalf("unknown chain: removed %d, %v", n, err)
	}
	job.Status = "error"
	if err := r.store.UpdateJob(job); err != nil {
		t.Fatal(err)
	}
	if n, err := ApplyRetention(r.store, tgt); err != nil || n != 2 {
		t.Fatalf("removed %d, %v; want the old run and the failed one", n, err)
	}
	if _, err := os.Stat(disk); !os.IsNotExist(err) {
		t.Fatalf("the failed disk is still there: %v", err)
	}
}

func TestScheduleOfADeletedTargetAlerts(t *testing.T) {
	r, tgt := retentionFixture(t, RetentionPolicy{}, "alpha")
	alerts := make(chan string, 1)
	r.alertFunc = func(_, _, text string) { alerts <- text }
	sc, err := r.store.CreateSchedule("nightly", "0 2 * * *", tgt.ID, "full")
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock() // another run
	done := make(chan struct{})
	go func() { r.fire(sc.ID); close(done) }()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for len(r.store.ListJobs(0)) == 0 {
		select {
		case <-done:
			r.mu.Unlock()
			t.Fatal("scheduled run ended before it was queued")
		case <-deadline.C:
			r.mu.Unlock()
			t.Fatal("scheduled job was not queued")
		case <-time.After(time.Millisecond):
		}
	}
	r.store.mu.Lock()
	delete(r.store.targets, tgt.ID)
	r.store.mu.Unlock()
	r.mu.Unlock()
	<-done
	if now, _ := r.store.GetSchedule(sc.ID); now.LastStatus != "error" || len(alerts) != 1 {
		t.Fatalf("last status %q, %d alerts", now.LastStatus, len(alerts))
	}
	if job := r.store.ListJobs(0)[0]; job.Status != "error" || job.EndedAt.IsZero() {
		t.Fatalf("job = %+v", job)
	}
}

func TestUnreadableHistoryIsSetAside(t *testing.T) {
	dir := t.TempDir()
	if _, err := New(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "backup", "jobs.json")
	for _, content := range []string{"", `{"version":1,"jobs":[{"id":"a"`} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := New(dir)
		if err != nil {
			t.Fatalf("New with %q = %v", content, err)
		}
		if _, err := s.RecordJob(Job{TargetID: "default", Status: "running"}); err != nil {
			t.Fatal(err)
		}
	}
	if aside, _ := filepath.Glob(path + ".corrupt-*"); len(aside) != 2 {
		t.Fatalf("set aside: %v", aside)
	}
	// The targets are not history: without them the panel must not start empty.
	if err := os.WriteFile(filepath.Join(dir, "backup", "targets.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir); err == nil {
		t.Fatal("started without its targets")
	}
}

func TestPBSRestoreTriesTheOldKeys(t *testing.T) {
	fakePBS(t, `
case "$1 $2" in
  "snapshot list") echo '[{"backup-type":"host","backup-id":"webkvm","backup-time":1,"size":1,"comment":"webkvm-run=`+pbsTestSuffix+`"}]' ;;
  "restore "*)
    out="$4"
    while [ "$#" -gt 0 ]; do [ "$1" = --keyfile ] && key="$(cat "$2")"; shift; done
    [ "$key" = old-key ] || { echo "wrong key" >&2; exit 1; }
    echo data > "$out/webkvm-h-`+pbsTestSuffix+`-web.tar.zst" ;;
esac
`)
	target := Target{ID: "pbs", Type: TargetPBS, Repository: "user@pbs@host:store", BackupID: "webkvm",
		Secret: TargetSecret{Password: "secret", EncryptionKey: "new-key", PreviousKeys: []string{"older-key", "old-key"}}}
	names, err := pbsRestoreRun(target, pbsTestSuffix, filepath.Join(t.TempDir(), "out"))
	if err != nil || len(names) != 1 {
		t.Fatalf("restore = %v, %v", names, err)
	}
	target.Secret.PreviousKeys = nil
	if _, err := pbsRestoreRun(target, pbsTestSuffix, filepath.Join(t.TempDir(), "out")); err == nil || !strings.Contains(err.Error(), "pbs restore failed") || strings.Contains(err.Error(), "wrong key") {
		t.Fatalf("without the old key = %v", err)
	}
}

func TestPBSKeyChangeKeepsTheOldOne(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts := TargetOptions{Repository: "user@pbs@host:store", BackupID: "webkvm", Password: "secret", EncryptionKey: "first"}
	tgt, err := s.CreateTargetOpts("pbs", "", TargetPBS, "all", nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	update := func(kind TargetType, path string, opts TargetOptions) TargetSecret {
		t.Helper()
		if _, err := s.UpdateTarget(tgt.ID, nil, &path, &kind, nil, nil, nil, &opts); err != nil {
			t.Fatal(err)
		}
		now, _ := s.GetTarget(tgt.ID)
		return now.Secret
	}
	opts.EncryptionKey = "second"
	if got := update(TargetPBS, "", opts); got.EncryptionKey != "second" || strings.Join(got.PreviousKeys, " ") != "first" {
		t.Fatalf("after a new key: %d old ones", len(got.PreviousKeys))
	}
	// A key file of PBS must not become the passphrase of a folder.
	if got := update(TargetLocal, filepath.Join(t.TempDir(), "copies"), TargetOptions{}); got.EncryptionKey != "" || len(got.PreviousKeys) != 2 {
		t.Fatalf("after changing to a folder: active key %v, %d old ones", got.EncryptionKey != "", len(got.PreviousKeys))
	}
}

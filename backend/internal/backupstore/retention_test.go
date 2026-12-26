package backupstore

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// mkRun builds a run with a deterministic suffix + UTC newest time.
func mkRun(day time.Time, hour int, n int) retentionRun {
	ts := day.Add(time.Duration(hour) * time.Hour)
	return retentionRun{
		Suffix:     fmt.Sprintf("%s-%s", ts.UTC().Format("20060102T150405.000000000Z"), fmt.Sprintf("abc%02d", n)),
		NewestTime: ts.UTC(),
	}
}

// TestDecideRetention_MonthlyKeepsNewestPerMonth: 30 runs repartidos en 3
// meses (10 por mes). KeepMonthly=1 debe conservar EXACTAMENTE el run más
// nuevo de cada mes (3 en total), ordenados de forma determinista.
func TestDecideRetention_MonthlyKeepsNewestPerMonth(t *testing.T) {
	var runs []retentionRun
	// 3 meses: enero, febrero, marzo. 10 runs por mes en los días 5..14
	// (siempre dentro del mes, sin desbordes), más nuevos al final (d=9).
	for m := 0; m < 3; m++ {
		for d := 0; d < 10; d++ {
			day := time.Date(2026, time.Month(1+m), 5+d, 12, 0, 0, 0, time.UTC)
			runs = append(runs, mkRun(day, 0, d))
		}
	}
	policy := RetentionPolicy{KeepMonthly: 1}
	keep := decideRetention(policy, time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), runs)

	// El más nuevo de cada mes es el día 14 (d=9).
	want := map[string]bool{}
	for m := 0; m < 3; m++ {
		newest := mkRun(time.Date(2026, time.Month(1+m), 14, 12, 0, 0, 0, time.UTC), 0, 9)
		want[newest.Suffix] = true
	}
	if len(keep) != 3 {
		t.Fatalf("keep = %d runs, want 3 (one per month)", len(keep))
	}
	for suf := range want {
		if !keep[suf] {
			t.Errorf("monthly newest %q not kept", suf)
		}
	}
	// Ningún run no-newest de cada mes debe conservarse.
	for _, rr := range runs {
		if want[rr.Suffix] {
			continue
		}
		if keep[rr.Suffix] {
			t.Errorf("run %q should NOT be kept by KeepMonthly=1", rr.Suffix)
		}
	}
}

// TestDecideRetention_DailyAndWeekly: KeepDaily=1 conserva el más nuevo de
// cada día; KeepWeekly=1 el más nuevo de cada semana ISO. 30 runs con fechas
// únicas repartidas en 3 meses.
func TestDecideRetention_DailyAndWeekly(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var runs []retentionRun
	distinctDays := 0
	for i := 0; i < 30; i++ {
		day := base.AddDate(0, 0, i*3) // 30 runs, un día distinto cada uno
		distinctDays++
		runs = append(runs, mkRun(day, 10, i))
	}
	now := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)

	// KeepDaily=1: uno por cada día distinto.
	keepD := decideRetention(RetentionPolicy{KeepDaily: 1}, now, runs)
	if len(keepD) != distinctDays {
		t.Errorf("KeepDaily kept %d runs, want %d distinct days", len(keepD), distinctDays)
	}
	for _, rr := range runs {
		if !keepD[rr.Suffix] {
			t.Errorf("daily run %q should be kept", rr.Suffix)
		}
	}

	// KeepWeekly=1: uno por semana ISO (30 días / 7 ≈ 5 semanas).
	keepW := decideRetention(RetentionPolicy{KeepWeekly: 1}, now, runs)
	weekly := 0
	seen := map[string]bool{}
	for _, rr := range runs {
		k := retentionBucket(rr.NewestTime, "weekly")
		if !seen[k] {
			seen[k] = true
			weekly++
		}
	}
	if len(keepW) != weekly {
		t.Errorf("KeepWeekly kept %d runs, want %d distinct ISO weeks", len(keepW), weekly)
	}
}

// TestDecideRetention_CombinedOR: con varias reglas, un run se conserva si
// CUALQUIER regla lo selecciona (OR) — el run más nuevo se conserva siempre
// por KeepLast, los de la última semana por KeepDays, etc.
func TestDecideRetention_CombinedOR(t *testing.T) {
	now := time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)
	old := now.AddDate(0, -2, 0) // hace 2 meses
	runs := []retentionRun{
		mkRun(now, 9, 0),                    // el más reciente
		mkRun(now.Add(-24*time.Hour), 9, 1), // ayer
		mkRun(old.Add(-24*time.Hour), 9, 2), // viejo (hace ~2 meses)
	}
	policy := RetentionPolicy{KeepLast: 1, KeepDays: 2, KeepMonthly: 1}
	keep := decideRetention(policy, now, runs)
	for _, rr := range runs {
		if !keep[rr.Suffix] {
			t.Errorf("combined policy should keep %q", rr.Suffix)
		}
	}
	// Con KeepLast=1 solamente, solo se conserva el más nuevo.
	keepLast := decideRetention(RetentionPolicy{KeepLast: 1}, now, runs)
	if len(keepLast) != 1 || !keepLast[runs[0].Suffix] {
		t.Errorf("KeepLast=1 kept %d, want only the newest", len(keepLast))
	}
}

// TestDecideRetention_Disabled: sin política no se conserva nada (nada que
// borrar).
func TestDecideRetention_Disabled(t *testing.T) {
	runs := []retentionRun{mkRun(time.Now(), 1, 0)}
	keep := decideRetention(RetentionPolicy{}, time.Now(), runs)
	if len(keep) != 0 {
		t.Errorf("disabled policy kept %d runs", len(keep))
	}
}

// TestRetentionBucket_UTC: los buckets usan UTC de forma consistente; un
// timestamp cerca de medianoche UTC no mezcla zonas.
func TestRetentionBucket_UTC(t *testing.T) {
	// 2026-01-01 23:59 UTC en una zona -05 sería 2026-01-01 local, pero el
	// bucket debe seguir siendo 2026-01-02 UTC.
	ts := time.Date(2026, 1, 1, 23, 59, 0, 0, time.UTC)
	if got := retentionBucket(ts, "daily"); got != "2026-01-01" {
		t.Errorf("daily bucket = %q, want 2026-01-01 (UTC)", got)
	}
	if got := retentionBucket(ts, "monthly"); got != "2026-01" {
		t.Errorf("monthly bucket = %q, want 2026-01", got)
	}
	y, w := ts.ISOWeek()
	if got := retentionBucket(ts, "weekly"); got != fmt.Sprintf("%04d-W%02d", y, w) {
		t.Errorf("weekly bucket = %q", got)
	}
}

func newRetentionTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func recordFleetRuns(t *testing.T, s *Store, targetID string, filenames ...string) {
	t.Helper()
	for _, filename := range filenames {
		if err := s.recordRunScope(targetID, runSuffixFromFilename(filename), ""); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRetentionFailedRunDoesNotDisplaceGoodRuns(t *testing.T) {
	dir := t.TempDir()
	s := newRetentionTestStore(t, dir)
	pool := filepath.Join(dir, "pool")
	if err := os.Mkdir(pool, 0755); err != nil {
		t.Fatal(err)
	}
	tgt, err := s.CreateTargetOpts("local", pool, TargetLocal, "all", nil, TargetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for i := 0; i < 7; i++ {
		at := time.Date(2026, 1, i+1, 0, 0, 0, 0, time.UTC)
		name := fmt.Sprintf("webkvm-h-%s-aaa%03d-config.tar.zst", at.Format("20060102T150405.000000000Z"), i)
		path := filepath.Join(pool, name)
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
		if i == 6 { // no catalog scope or job: legacy
			continue
		}
		recordFleetRuns(t, s, tgt.ID, name)
		status := "success"
		job := Job{TargetID: tgt.ID, Filename: name, Mode: "full", Status: status, StartedAt: at}
		if i == 5 {
			job.Status = "error"
			job.Filename = ""
			job.RunSuffix = runSuffixFromFilename(name)
		}
		if _, err := s.RecordJob(job); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.RecordJob(Job{TargetID: tgt.ID, Filename: names[0], Status: "error", Stage: "failed", StartedAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	tgt.Retention = RetentionPolicy{KeepLast: 5}
	s.targets[tgt.ID].Retention = tgt.Retention
	removed, err := ApplyRetention(s, tgt)
	if err != nil || removed != 1 {
		t.Fatalf("removed=%d err=%v", removed, err)
	}
	for i, name := range names {
		_, err := os.Stat(filepath.Join(pool, name))
		if i == 5 && !os.IsNotExist(err) || i != 5 && err != nil {
			t.Errorf("run %d: %v", i, err)
		}
	}
}

// TestApplyRetention_PrunesOldLocalRuns: con un target local y una política,
// ApplyRetention borra los runs viejos y conserva los nuevos.
func TestApplyRetention_PrunesOldLocalRuns(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	pool := filepath.Join(dir, "pool")
	if err := os.MkdirAll(pool, 0o755); err != nil {
		t.Fatal(err)
	}
	tgt, err := s.CreateTargetOpts("loc", pool, TargetLocal, "all", nil, TargetOptions{})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	// 3 runs viejos + 1 reciente. Fechamos los viejos con mtimes antiguos
	// (el algoritmo ordena por Modified, no por el nombre).
	old := []struct {
		name string
		at   time.Time
	}{
		{"webkvm-h-20260101T120000.000000000Z-aaa001-config.tar.zst", time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)},
		{"webkvm-h-20260102T120000.000000000Z-aaa002-config.tar.zst", time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)},
		{"webkvm-h-20260103T120000.000000000Z-aaa003-config.tar.zst", time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)},
	}
	recent := "webkvm-h-" + now.Format("20060102T150405.000000000Z") + "-bbb004-config.tar.zst"
	for _, f := range old {
		if err := os.WriteFile(filepath.Join(pool, f.name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		recordFleetRuns(t, s, tgt.ID, f.name)
		if err := os.Chtimes(filepath.Join(pool, f.name), f.at, f.at); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pool, recent), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	recordFleetRuns(t, s, tgt.ID, recent)
	tgt.Retention = RetentionPolicy{KeepLast: 1}
	// The run that asks for this began with that policy; it was edited since.
	for _, now := range []RetentionPolicy{{}, {KeepLast: 30}} {
		s.targets[tgt.ID].Retention = now
		if removed, err := ApplyRetention(s, tgt); err != nil || removed != 0 {
			t.Fatalf("policy %+v removed %d runs (%v)", now, removed, err)
		}
	}
	s.targets[tgt.ID].Retention = tgt.Retention
	removed, err := ApplyRetention(s, tgt)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 3 {
		t.Errorf("removed %d runs, want 3", removed)
	}
	// El reciente se conserva; los viejos no.
	if _, err := os.Stat(filepath.Join(pool, recent)); err != nil {
		t.Error("recent run was pruned")
	}
	for _, f := range old {
		if _, err := os.Stat(filepath.Join(pool, f.name)); !os.IsNotExist(err) {
			t.Errorf("old run %s should be gone", f.name)
		}
	}
}

// TestSweepRetention_IsolatesFailures: un target con retención que falla
// (p.ej. listado inaccesible) NO aborta el sweep — el siguiente target se
// procesa igualmente.
func TestSweepRetention_IsolatesFailures(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Target que falla: path inexistente + retención activa.
	badPath := filepath.Join(dir, "nope")
	badTgt, err := s.CreateTargetOpts("bad", badPath, TargetLocal, "all", nil, TargetOptions{Retention: RetentionPolicy{KeepLast: 1}})
	if err != nil {
		t.Fatal(err)
	}
	_ = badTgt
	// Target bueno: pool local con un run viejo.
	goodPath := filepath.Join(dir, "good-pool")
	if err := os.MkdirAll(goodPath, 0o755); err != nil {
		t.Fatal(err)
	}
	goodTgt, err := s.CreateTargetOpts("good", goodPath, TargetLocal, "all", nil, TargetOptions{Retention: RetentionPolicy{KeepLast: 1}})
	if err != nil {
		t.Fatal(err)
	}
	_ = goodTgt
	// Escribir un run viejo + uno reciente en el bueno: KeepLast=1
	// conserva el reciente y poda el viejo. Mtimes explícitos para que la
	// ordenación sea determinista.
	oldFile := "webkvm-h-20260101T120000.000000000Z-ccc001-config.tar.zst"
	recent := "webkvm-h-" + time.Now().UTC().Format("20060102T150405.000000000Z") + "-ccc002-config.tar.zst"
	for _, f := range []string{oldFile, recent} {
		if err := os.WriteFile(filepath.Join(goodPath, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	recordFleetRuns(t, s, goodTgt.ID, oldFile, recent)
	oldAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(goodPath, oldFile), oldAt, oldAt); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	removed, _ := sweepRetention(s, logger)
	// El sweep completo: el bueno debe haber borrado su run viejo.
	if removed != 1 {
		t.Errorf("sweep removed %d, want 1 (the good target's old run)", removed)
	}
	if _, err := os.Stat(filepath.Join(goodPath, oldFile)); !os.IsNotExist(err) {
		t.Error("good target old run should have been pruned despite the bad target failing")
	}
}

// TestSweepRetention_SingleVMRunsDoNotPruneFleet: ad-hoc single-VM runs
// (Job.ScopeVMID, the per-VM "Backup now") must never count toward the
// fleet KeepLast. Before the fix, 3 clicks on one VM with KeepLast=2
// pruned every fleet run of the target — via the post-run prune and the
// janitor alike. Exercises the janitor (sweepRetention) path.
func TestSweepRetention_SingleVMRunsDoNotPruneFleet(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	pool := filepath.Join(dir, "pool")
	if err := os.MkdirAll(pool, 0o755); err != nil {
		t.Fatal(err)
	}
	tgt, err := s.CreateTargetOpts("loc", pool, TargetLocal, "all", nil, TargetOptions{Retention: RetentionPolicy{KeepLast: 2}})
	if err != nil {
		t.Fatal(err)
	}

	write := func(name string, at time.Time) {
		t.Helper()
		p := filepath.Join(pool, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	name := func(day int, rnd, part string) string {
		return fmt.Sprintf("webkvm-h-202601%02dT120000.000000000Z-%s-%s.tar.zst", day, rnd, part)
	}
	at := func(day int) time.Time { return time.Date(2026, 1, day, 12, 0, 0, 0, time.UTC) }

	// Fleet runs (two VMs + config), days 1 and 2.
	for _, d := range []struct {
		day int
		rnd string
	}{{1, "fff001"}, {2, "fff002"}} {
		write(name(d.day, d.rnd, "vma"), at(d.day))
		write(name(d.day, d.rnd, "vmb"), at(d.day))
		config := name(d.day, d.rnd, "config")
		write(config, at(d.day))
		if _, err := s.RecordJob(Job{TargetID: tgt.ID, Mode: "full", Stage: "done", Status: "success", StartedAt: at(d.day), Filename: config}); err != nil {
			t.Fatal(err)
		}
	}
	// Three ad-hoc single-VM runs of vm-a, days 3..5, recorded as scoped jobs.
	for i, d := range []int{3, 4, 5} {
		rnd := fmt.Sprintf("aaa00%d", i+1)
		files := []string{name(d, rnd, "vma"), name(d, rnd, "config")}
		for _, f := range files {
			write(f, at(d))
		}
		if _, err := s.RecordJob(Job{TargetID: tgt.ID, ScopeVMID: "vm-a", Status: "success", StartedAt: at(d), Filename: files[1], Filenames: files}); err != nil {
			t.Fatal(err)
		}
	}

	// An archive with no trustworthy backup job must stay out of every group.
	unknown := name(6, "eee001", "config")
	write(unknown, at(6))
	// Reconcile can adopt an orphan into the display history without knowing
	// whether it was a fleet or a per-VM backup.
	if _, err := s.RecordJob(Job{TargetID: tgt.ID, Mode: "full", Status: "success", StartedAt: at(6), Filename: unknown}); err != nil {
		t.Fatal(err)
	}
	// Simulate upgrading a store written before the separate catalog existed.
	if err := os.Remove(s.runScopesPath()); err != nil {
		t.Fatal(err)
	}
	s = newRetentionTestStore(t, dir)
	// Rotate the global display history and restart as the janitor would see it.
	for i := range 200 {
		id := fmt.Sprintf("new-%d", i)
		s.jobs[id] = &Job{ID: id, TargetID: "other-target", StartedAt: at(7).Add(time.Duration(i))}
	}
	if err := s.saveJobs(); err != nil {
		t.Fatal(err)
	}
	s = newRetentionTestStore(t, dir)
	for _, j := range s.ListJobs(0) {
		if j.TargetID == tgt.ID {
			t.Fatal("fixture failed to evict all jobs for the target")
		}
	}

	removed, err := sweepRetention(s, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Errorf("removed %d runs, want 1 (only the oldest ad-hoc vm-a run)", removed)
	}
	for _, f := range []string{
		name(1, "fff001", "vmb"), name(1, "fff001", "config"),
		name(2, "fff002", "vmb"), name(2, "fff002", "config"),
		name(4, "aaa002", "vma"), name(5, "aaa003", "vma"), unknown,
	} {
		if _, err := os.Stat(filepath.Join(pool, f)); err != nil {
			t.Errorf("%s should be kept: %v", f, err)
		}
	}
	s = newRetentionTestStore(t, dir)
	if _, ok := s.targetRunScopes(tgt.ID)[runSuffixFromFilename(name(3, "aaa001", "vma"))]; ok {
		t.Fatal("successfully deleted run still has a scope record")
	}
	if _, err := os.Stat(filepath.Join(pool, name(3, "aaa001", "vma"))); !os.IsNotExist(err) {
		t.Errorf("oldest ad-hoc vm-a run should be pruned")
	}
}

// TestApplyRetention_IncrementalChainProtectedEvenWithoutJobRecords verifies
// that active chains keep their base and all intermediate runs even when
// KeepLast=1 would otherwise prune them, and even when job records have been evicted.
func TestApplyRetention_IncrementalChainProtectedEvenWithoutJobRecords(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	pool := filepath.Join(dir, "pool")
	if err := os.MkdirAll(pool, 0o755); err != nil {
		t.Fatal(err)
	}

	tgt, err := s.CreateTargetOpts("loc", pool, TargetLocal, "all", nil, TargetOptions{
		Retention: RetentionPolicy{KeepLast: 1},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Base run (old)
	baseFile := "webkvm-testhost-20260101T120000.000000000Z-111111-vm1-vda.qcow2"
	baseCfg := "webkvm-testhost-20260101T120000.000000000Z-111111-config.tar.zst"
	// Incremental run (recent)
	incFile := "webkvm-testhost-20260102T120000.000000000Z-222222-vm1-vda.qcow2"
	incCfg := "webkvm-testhost-20260102T120000.000000000Z-222222-config.tar.zst"

	for _, f := range []string{baseFile, baseCfg, incFile, incCfg} {
		if err := os.WriteFile(filepath.Join(pool, f), []byte("dummy-qcow2"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	_ = os.Chtimes(filepath.Join(pool, baseFile), oldAt, oldAt)
	_ = os.Chtimes(filepath.Join(pool, baseCfg), oldAt, oldAt)
	newAt := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	_ = os.Chtimes(filepath.Join(pool, incFile), newAt, newAt)
	_ = os.Chtimes(filepath.Join(pool, incCfg), newAt, newAt)

	recordFleetRuns(t, s, tgt.ID, baseFile, incFile)
	// Chain recorded with nonexistent job IDs (simulates evicted job records)
	cs := NewChainStore(s.dataDir, tgt.ID)
	_, _ = cs.AppendEntry("vm1", tgt.ID, "vm1", CheckpointEntry{
		Name:       "chk-1",
		JobID:      "evicted-j1",
		BackupFile: baseFile,
		DiskFiles:  map[string]string{"vda": baseFile},
		Parent:     "",
		Mode:       "full",
		CreatedAt:  oldAt,
	})
	_, _ = cs.AppendEntry("vm1", tgt.ID, "vm1", CheckpointEntry{
		Name:       "chk-2",
		JobID:      "evicted-j2",
		BackupFile: incFile,
		DiskFiles:  map[string]string{"vda": incFile},
		Parent:     "chk-1",
		Mode:       "incremental",
		CreatedAt:  newAt,
	})

	removed, err := ApplyRetention(s, tgt)
	if err != nil {
		t.Fatalf("ApplyRetention failed: %v", err)
	}

	if removed != 0 {
		t.Errorf("removed = %d, want 0 because base run is part of an active chain", removed)
	}

	// Verify all files are still present
	for _, f := range []string{baseFile, baseCfg, incFile, incCfg} {
		if _, err := os.Stat(filepath.Join(pool, f)); err != nil {
			t.Errorf("file %s should be kept, got err: %v", f, err)
		}
	}
	if _, err := s.RecordJob(Job{TargetID: tgt.ID, Mode: "incremental", Filename: baseFile, Status: "error", StartedAt: oldAt}); err != nil {
		t.Fatal(err)
	}
	if removed, err := ApplyRetention(s, tgt); err != nil || removed != 0 {
		t.Fatalf("failed base still needed by good chain: removed=%d err=%v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(pool, baseFile)); err != nil {
		t.Fatalf("required failed base removed: %v", err)
	}
}

func TestApplyRetentionKeepsSharedRunAndStopsOnUnreadableCatalog(t *testing.T) {
	dir := t.TempDir()
	store, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	pool := filepath.Join(dir, "pool")
	if err := os.Mkdir(pool, 0o700); err != nil {
		t.Fatal(err)
	}
	target, err := store.CreateTargetOpts("loc", pool, TargetLocal, "all", nil, TargetOptions{
		Retention: RetentionPolicy{KeepLast: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	const (
		standalone = "webkvm-host-20260101T120000.000000000Z-111111-config.tar.zst"
		baseA      = "webkvm-host-20260102T120000.000000000Z-222222-a-vda.qcow2"
		baseB      = "webkvm-host-20260102T120000.000000000Z-222222-b-vda.qcow2"
		incrementB = "webkvm-host-20260103T120000.000000000Z-333333-b-vda.qcow2"
	)
	for i, filename := range []string{standalone, baseA, baseB, incrementB} {
		path := filepath.Join(pool, filename)
		if err := os.WriteFile(path, []byte(filename), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Date(2026, 1, i+1, 12, 0, 0, 0, time.UTC)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	recordFleetRuns(t, store, target.ID, standalone, baseA, incrementB)
	catalog := NewChainStore(store.dataDir, target.ID)
	if removed, err := ApplyRetention(store, target); err == nil || removed != 0 {
		t.Fatalf("missing catalog: removed=%d err=%v; want error and no deletion", removed, err)
	}
	if err := os.WriteFile(catalog.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if removed, err := ApplyRetention(store, target); err == nil || removed != 0 {
		t.Fatalf("unreadable catalog: removed=%d err=%v; want error and no deletion", removed, err)
	}
	chains := []*Chain{
		{VMID: "b", Entries: []CheckpointEntry{{BackupFile: baseB}, {BackupFile: incrementB}}},
		{VMID: "a", Entries: []CheckpointEntry{{BackupFile: baseA}}},
	}
	for range 2 {
		if err := catalog.Save(chains); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyRetention(store, target); err != nil {
			t.Fatal(err)
		}
		for _, filename := range []string{baseA, baseB, incrementB} {
			if _, err := os.Stat(filepath.Join(pool, filename)); err != nil {
				t.Fatalf("retention lost %s: %v", filename, err)
			}
		}
		chains[0], chains[1] = chains[1], chains[0]
	}
	if _, err := store.RemoveBackupRun(target, runSuffixFromFilename(baseA)); err == nil {
		t.Fatal("manual deletion must reject a run shared by incremental chains")
	}
	if err := store.RemoveBackupFile(target, baseB); err == nil {
		t.Fatal("manual deletion must reject a file belonging to an incremental chain")
	}
	if _, err := os.Stat(filepath.Join(pool, standalone)); !os.IsNotExist(err) {
		t.Fatalf("expired standalone copy should be gone, stat err=%v", err)
	}
}

func TestApplyRetentionKeepsCatalogAfterPartialDeletion(t *testing.T) {
	dir := t.TempDir()
	store, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.CreateTargetOpts("loc", dir, TargetLocal, "all", nil, TargetOptions{
		Retention: RetentionPolicy{KeepLast: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	const (
		oldDisk   = "webkvm-host-20260101T120000.000000000Z-111111-a-vda.qcow2"
		oldConfig = "webkvm-host-20260101T120000.000000000Z-111111-config.tar.zst"
		newConfig = "webkvm-host-20260102T120000.000000000Z-222222-config.tar.zst"
	)
	for _, name := range []string{oldDisk, newConfig} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A symlink in place of the old config must fail the deletion of that run.
	if err := os.Symlink(newConfig, filepath.Join(dir, oldConfig)); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, oldDisk), old, old); err != nil {
		t.Fatal(err)
	}
	newest := time.Now().Add(24 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, newConfig), newest, newest); err != nil {
		t.Fatal(err)
	}
	recordFleetRuns(t, store, target.ID, oldDisk, newConfig)
	catalog := NewChainStore(store.dataDir, target.ID)
	if err := catalog.Save([]*Chain{{VMID: "a", Entries: []CheckpointEntry{{BackupFile: oldDisk}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyRetention(store, target); err == nil {
		t.Fatal("partial run deletion should return an error")
	}
	reopened := newRetentionTestStore(t, dir)
	if _, ok := reopened.targetRunScopes(target.ID)[runSuffixFromFilename(oldDisk)]; !ok {
		t.Fatal("partially deleted run lost its scope record")
	}
	if chain, err := catalog.GetChain("a"); err != nil || chain == nil {
		t.Fatalf("catalog was lost after partial deletion: chain=%v err=%v", chain, err)
	}
	if err := os.Remove(filepath.Join(dir, oldConfig)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, oldConfig), []byte(oldConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, oldConfig), old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyRetention(store, target); err != nil {
		t.Fatal(err)
	}
	if chain, err := catalog.GetChain("a"); err != nil || chain != nil {
		t.Fatalf("completed deletion must clear the chain: chain=%v err=%v", chain, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, newConfig)); err != nil || string(data) != newConfig {
		t.Fatalf("retained config changed: data=%q err=%v", data, err)
	}
}

func TestDeleteBackupRunMatchesTheCompleteSuffix(t *testing.T) {
	target := Target{Type: TargetLocal, Path: t.TempDir()}
	const (
		suffix  = "20260101T120000.000000000Z-abcdef"
		expired = "webkvm-host-" + suffix + "-config.tar.zst"
		keep    = "webkvm-host-" + suffix + "123456-config.tar.zst"
	)
	for _, file := range []string{expired, keep} {
		if err := os.WriteFile(filepath.Join(target.Path, file), []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if count, err := DeleteBackupRun(target, suffix); err != nil || count != 1 {
		t.Fatalf("delete exact run: removed=%d err=%v", count, err)
	}
	if got, err := os.ReadFile(filepath.Join(target.Path, keep)); err != nil || string(got) != keep {
		t.Fatalf("unrelated run changed: got=%q err=%v", got, err)
	}
}

// Retention engine (V13-BCK-03).
//
// Retention is split into a PURE decision (decideRetention — no I/O,
// fully unit-testable) and the I/O wrapper (ApplyRetention, the janitor).
// Time bucketing is done strictly in UTC for all tiers (daily / weekly /
// monthly) so a policy never mixes timezones.
//
// Failure isolation: a single failing target or a single failing run never
// aborts a pass — errors are logged and the loop continues, so the 6-hour
// janitor always visits every target regardless of one being unreachable.
package backupstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"webkvm/internal/safego"
)

// retentionBucket returns the UTC bucket key for a run's newest time under
// a tier. All three tiers use UTC consistently.
func retentionBucket(t time.Time, period string) string {
	t = t.UTC()
	switch period {
	case "daily":
		return t.Format("2006-01-02")
	case "weekly":
		y, w := t.ISOWeek()
		return fmt.Sprintf("%04d-W%02d", y, w)
	case "monthly":
		return t.Format("2006-01")
	}
	return ""
}

// decideRetention computes the set of run suffixes to KEEP for a policy.
// It is PURE: given runs (suffix + newest time) and a UTC "now", it never
// touches I/O. Semantics (OR across all rules, consistent with the original
// KeepLast||KeepDays):
//
//   - KeepLast: keep the N newest runs.
//   - KeepDays: keep runs younger than N days.
//   - KeepDaily / KeepWeekly / KeepMonthly: for each UTC bucket, keep the
//     N newest runs that fall in that bucket.
//   - The newest run, always: if no backup has gone well for a while, KeepDays
//     alone would delete the last one there is.
//
// Runs are sorted newest-first so tiered picks and KeepLast are
// deterministic regardless of input order.
//
// A run whose time the storage backend could not report is KEPT, always.
// S3-compatible providers (MinIO, Ceph RGW, Cloudflare R2, several NAS
// gateways) do not always return LastModified, and SFTP relays can
// report the epoch; the value then arrives as the zero time, i.e. the
// year 1. Such a run fails KeepDays (now - year 1 dwarfs any window),
// buckets into a month nobody else is in, and sorts last — so it fails
// every rule and ApplyRetention deletes it. Retention is the one place
// in the backup path that destroys data unattended, and the asymmetry
// is stark: deleting wrongly loses the only copy, keeping wrongly costs
// some disk until an operator notices. So an undatable run is kept and
// the condition is logged, rather than guessed at.
func decideRetention(policy RetentionPolicy, now time.Time, runs []retentionRun) map[string]bool {
	keep := map[string]bool{}
	if !policy.Enabled() {
		return keep
	}
	sorted := make([]retentionRun, len(runs))
	copy(sorted, runs)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].NewestTime.After(sorted[j].NewestTime) })

	for _, rr := range sorted {
		if rr.NewestTime.IsZero() {
			keep[rr.Suffix] = true
			slog.Warn("backup_retention_undated_run_kept",
				"run", rr.Suffix,
				"hint", "storage backend reported no modification time; run excluded from pruning until it has one")
		}
	}

	for i, rr := range sorted {
		if i < max(policy.KeepLast, 1) {
			keep[rr.Suffix] = true
		}
		if policy.KeepDays > 0 && now.Sub(rr.NewestTime) <= time.Duration(policy.KeepDays)*24*time.Hour {
			keep[rr.Suffix] = true
		}
	}

	for _, tier := range []struct {
		n      int
		period string
	}{
		{policy.KeepDaily, "daily"},
		{policy.KeepWeekly, "weekly"},
		{policy.KeepMonthly, "monthly"},
	} {
		if tier.n <= 0 {
			continue
		}
		perBucket := map[string][]retentionRun{}
		for _, rr := range sorted { // already newest-first
			k := retentionBucket(rr.NewestTime, tier.period)
			perBucket[k] = append(perBucket[k], rr)
		}
		for _, bucketRuns := range perBucket {
			for i := 0; i < len(bucketRuns) && i < tier.n; i++ {
				keep[bucketRuns[i].Suffix] = true
			}
		}
	}
	return keep
}

// ApplyRetention prunes a target's old runs according to its policy.
// Runs are removed as whole units (DeleteBackupRun); a failure on ONE run
// is logged and the pass continues — leftover files of a partially-deleted
// run are re-pruned on the next cycle (idempotent, no panic, no blocked
// queue). Returns the number of runs removed and the first error, if any.
func ApplyRetention(store *Store, tgt Target) (int, error) {
	if !tgt.Retention.Enabled() {
		return 0, nil
	}
	if store == nil {
		return 0, fmt.Errorf("retention requires the backup catalog")
	}
	defer store.LockTarget(tgt.ID)()
	// The policy may have changed during the run that asks for this.
	if now, ok := store.GetTarget(tgt.ID); ok {
		if tgt = now; !tgt.Retention.Enabled() {
			return 0, nil
		}
	}
	if err := tgt.shareReady(shareWaitRead); err != nil {
		return 0, err
	}
	files, err := ListBackupsOnTarget(tgt)
	if err != nil {
		return 0, err
	}
	present := make(map[string]bool, len(files))
	byRun := map[string]retentionRun{}
	for _, f := range files {
		present[f.Filename] = true
		suf := runSuffixFromFilename(f.Filename)
		if suf == "" {
			continue // legacy / foreign file: never managed
		}
		rr := byRun[suf]
		rr.Suffix = suf
		if f.Modified.After(rr.NewestTime) {
			rr.NewestTime = f.Modified
		}
		byRun[suf] = rr
	}
	if len(byRun) == 0 {
		return 0, nil
	}
	runs := make([]retentionRun, 0, len(byRun))
	for _, rr := range byRun {
		runs = append(runs, rr)
	}

	// Only known runs compete for retention slots, separately for the
	// fleet and for each VM. Unknown runs are kept, along with any chain
	// dependencies, since their scope cannot be inferred from storage.
	scopes := store.targetRunScopes(tgt.ID)
	latestStatus := map[string]string{}
	for _, job := range store.ListJobs(0) {
		if job.TargetID != tgt.ID || (job.Mode != "full" && job.Mode != "incremental" && job.RunSuffix == "") {
			continue
		}
		names := append([]string{job.Filename}, job.Filenames...)
		for _, file := range job.Files {
			names = append(names, file.Filename)
		}
		if isRunSuffix(job.RunSuffix) {
			names = append(names, "webkvm-h-"+job.RunSuffix+"-config.tar.zst")
		}
		for _, name := range names {
			suffix := runSuffixFromFilename(name)
			if scope, ok := scopes[suffix]; !ok || scope != job.ScopeVMID {
				continue
			}
			if _, seen := latestStatus[suffix]; !seen {
				latestStatus[suffix] = job.Status
				if job.Outcome == "partial" {
					latestStatus[suffix] = "partial"
				}
			}
		}
	}
	groups := map[string][]retentionRun{}
	partial := map[string]bool{} // runs that lack a VM, or part of one
	keep := map[string]bool{}
	for _, rr := range runs {
		scope, known := scopes[rr.Suffix]
		if !known || store.runInUse(tgt.ID, rr.Suffix) {
			keep[rr.Suffix] = true
			continue
		}
		status := latestStatus[rr.Suffix]
		if status == "error" {
			continue
		}
		if status != "" && status != "success" && status != "partial" {
			keep[rr.Suffix] = true
			continue
		}
		partial[rr.Suffix] = status == "partial"
		if tgt.Type != TargetPBS {
			idx, e := store.expectedRestoreFiles(tgt, rr.Suffix)
			if e != nil {
				return 0, e
			}
			missing := slices.ContainsFunc(idx.Files, func(name string) bool { return !present[name] })
			if missing || !idx.Complete && status == "success" {
				keep[rr.Suffix] = true
				continue
			}
			partial[rr.Suffix] = !idx.Complete
		}
		groups[scope] = append(groups[scope], rr)
	}
	if len(keep) > 0 {
		slog.Warn("backup_retention_unknown_scope_kept", "target", tgt.ID, "runs", len(keep))
	}
	now := time.Now().UTC()
	for _, g := range groups {
		for suf := range decideGroup(tgt.Retention, now, g, partial, files) {
			keep[suf] = true
		}
	}
	var catalog *ChainStore
	var chainRuns map[string]map[string]bool
	var keptChains map[string]bool
	if tgt.Type != TargetPBS {
		catalog = NewChainStore(store.dataDir, tgt.ID)
		chainRuns, err = store.backupChainRuns(catalog)
		if err != nil {
			return 0, fmt.Errorf("retention needs a readable chain catalog: %w", err)
		}
		indexed := make(map[string]bool)
		for _, runs := range chainRuns {
			for suffix := range runs {
				indexed[suffix] = true
			}
		}
		for _, file := range files {
			// shortcut: unknown incremental dependencies stop pruning; revisit when every chain is indexed.
			// Nothing can depend on a run that failed.
			if suffix := runSuffixFromFilename(file.Filename); suffix != "" && latestStatus[suffix] != "error" &&
				strings.HasSuffix(file.Filename, ".qcow2") && !indexed[suffix] {
				return 0, fmt.Errorf("retention cannot verify dependencies for incremental archive %s", file.Filename)
			}
		}
		keptChains = protectChainRuns(keep, chainRuns)
	}

	removed := 0
	var deleted []string
	var deleteErr error
	for _, rr := range runs {
		if keep[rr.Suffix] {
			continue
		}
		done, derr := store.claimRun(tgt.ID, rr.Suffix)
		n := 0
		if derr == nil {
			n, derr = DeleteBackupRun(tgt, rr.Suffix)
			done()
		}
		if derr != nil {
			deleteErr = errors.Join(deleteErr, fmt.Errorf("delete backup run %s: %w", rr.Suffix, derr))
			continue
		}
		if n > 0 {
			deleted = append(deleted, rr.Suffix)
			removed++
		}
	}
	// A failed run can belong to several chains. Keep the catalog intact on
	// partial failure so the next pass can still identify every dependency.
	if deleteErr != nil {
		return removed, errors.Join(deleteErr, store.forgetRunScopes(tgt.ID, deleted))
	}
	for vmID := range chainRuns {
		if !keptChains[vmID] {
			if _, err := catalog.DeleteChain(vmID); err != nil {
				deleteErr = errors.Join(deleteErr, fmt.Errorf("delete backup chain %s: %w", vmID, err))
			}
		}
	}

	return removed, errors.Join(deleteErr, store.forgetRunScopes(tgt.ID, deleted))
}

// decideGroup applies the policy to the runs of one scope. The ones that went well
// have their own slots: a VM that fails every night must not push out the last
// good copy of it.
func decideGroup(policy RetentionPolicy, now time.Time, runs []retentionRun, partial map[string]bool, files []BackupFile) map[string]bool {
	keep := decideRetention(policy, now, runs)
	good := slices.DeleteFunc(slices.Clone(runs), func(rr retentionRun) bool { return partial[rr.Suffix] })
	maps.Copy(keep, decideRetention(policy, now, good))

	newest := slices.MaxFunc(runs, func(a, b retentionRun) int { return a.NewestTime.Compare(b.NewestTime) })
	if !partial[newest.Suffix] {
		return keep
	}
	// What the newest run lacks is kept from the last one that has it.
	age := map[string]time.Time{}
	for _, rr := range runs {
		age[rr.Suffix] = rr.NewestTime
	}
	last := map[string]string{} // what a file has -> its newest run
	for _, f := range files {
		run := runSuffixFromFilename(f.Filename)
		if at, ok := age[run]; ok {
			_, what, _ := strings.Cut(f.Filename, run)
			if before, ok := last[what]; !ok || at.After(age[before]) {
				last[what] = run
			}
		}
	}
	for _, run := range last {
		keep[run] = true
	}
	return keep
}

func (s *Store) backupChainRuns(catalog *ChainStore) (map[string]map[string]bool, error) {
	chains, err := catalog.Load()
	if err != nil {
		return nil, err
	}
	byVM := make(map[string]map[string]bool)
	for _, chain := range chains {
		if chain.VMID == "" || byVM[chain.VMID] != nil {
			return nil, fmt.Errorf("invalid or duplicate VM in chain catalog: %q", chain.VMID)
		}
		runs := make(map[string]bool)
		for _, entry := range chain.Entries {
			matched := false
			addRun := func(filename string) {
				if suffix := runSuffixFromFilename(filename); suffix != "" {
					runs[suffix] = true
					matched = true
				}
			}
			addRun(entry.BackupFile)
			for _, filename := range entry.DiskFiles {
				addRun(filename)
			}
			if !matched && entry.JobID != "" {
				if job, ok := s.GetJob(entry.JobID); ok {
					addRun(job.Filename)
					for _, filename := range job.Filenames {
						addRun(filename)
					}
				}
			}
			if !matched {
				return nil, fmt.Errorf("no backup run for VM %q checkpoint %q", chain.VMID, entry.Name)
			}
		}
		if len(runs) > 0 {
			byVM[chain.VMID] = runs
		}
	}
	return byVM, nil
}

// Keeping one run protects every chain it belongs to, which may in turn
// protect runs shared with other chains.
func protectChainRuns(keep map[string]bool, chainRuns map[string]map[string]bool) map[string]bool {
	byRun := make(map[string][]string)
	for vmID, runs := range chainRuns {
		for suffix := range runs {
			byRun[suffix] = append(byRun[suffix], vmID)
		}
	}
	queue := make([]string, 0, len(keep))
	for suffix := range keep {
		queue = append(queue, suffix)
	}
	keptChains := make(map[string]bool)
	for i := 0; i < len(queue); i++ {
		for _, vmID := range byRun[queue[i]] {
			if keptChains[vmID] {
				continue
			}
			keptChains[vmID] = true
			for suffix := range chainRuns[vmID] {
				if !keep[suffix] {
					keep[suffix] = true
					queue = append(queue, suffix)
				}
			}
		}
	}
	return keptChains
}

// sweepRetention visits every target with a retention policy once. A
// failure (or panic) on one target is logged and NEVER aborts the cycle —
// the next target is still processed.
func sweepRetention(store *Store, logger *slog.Logger) (int, error) {
	if logger == nil {
		logger = slog.Default()
	}
	totalRemoved := 0
	var firstErr error
	for _, tgt := range store.ListTargets() {
		if !tgt.Retention.Enabled() || !tgt.Enabled { // a paused one gets no new runs
			continue
		}
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					logger.Error("backup_retention_panicked", "target", tgt.ID, "recover", rec)
					if firstErr == nil {
						firstErr = fmt.Errorf("retention panic on %s", tgt.ID)
					}
				}
			}()
			removed, err := ApplyRetention(store, tgt)
			totalRemoved += removed
			if err != nil {
				logger.Warn("backup_retention_target_failed", "target", tgt.ID, "err", err)
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			if removed > 0 {
				logger.Info("backup_retention_pruned", "target", tgt.ID, "removed_runs", removed)
			}
		}()
	}
	return totalRemoved, firstErr
}

// StartRetentionJanitor runs the retention sweep on a background ticker
// (default 6h). It is fully decoupled from the cron ticker that fires
// backup jobs — a slow target never blocks scheduled runs, and one
// failing target never aborts the cycle.
func StartRetentionJanitor(ctx context.Context, interval time.Duration, store *Store, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	go func() {
		defer safego.Recover("retention_sweep")
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				removed, _ := sweepRetention(store, logger)
				if removed > 0 {
					logger.Info("backup_retention_janitor_cycle", "removed_runs", removed)
				}
			}
		}
	}()
}

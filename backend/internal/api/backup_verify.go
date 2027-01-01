package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/backupstore"
	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/models"
	"webkvm/internal/safego"
	"webkvm/internal/vzdump"
)

// Restore verification: restore the newest successful backup of a VM as a
// throwaway domain on an isolated network, boot it, and record whether it came
// up. It answers "can I actually recover this machine?" instead of only "the
// archive checksum matches".

const (
	verifyNetworkName = "webkvm-verify"
	verifyNetworkCIDR = "10.199.0.0/24"
	verifyBootTimeout = 5 * time.Minute
	verifyPollEvery   = 5 * time.Second
)

// verifyRecord is the persisted result of one verification run.
type verifyRecord struct {
	VM            string    `json:"vm"`
	TargetID      string    `json:"target_id"`
	Filename      string    `json:"filename"`
	StartedAt     time.Time `json:"started_at"`
	EndedAt       time.Time `json:"ended_at"`
	DurationMS    int64     `json:"duration_ms"`
	Outcome       string    `json:"outcome"` // passed | partial | failed | unsupported
	AgentAnswered bool      `json:"agent_answered"`
	RanForSec     int       `json:"ran_for_sec"`
	Error         string    `json:"error,omitempty"`
	CleanupError  string    `json:"cleanup_error,omitempty"`
}

// runningVerifications serialises one verification per VM: two throwaway
// domains with the same disk source would fight over the archive.
var runningVerifications sync.Map

func (h *Handler) verifyRecordsDir() string {
	return filepath.Join(h.dataDir(), "backup-verify")
}

// latestJobArchive returns the newest successful VM archive of vm in the target.
func latestJobArchive(jobs []backupstore.Job, targetID, vm string) (string, bool) {
	for _, j := range jobs {
		if j.TargetID != targetID || j.Status != "success" {
			continue
		}
		for _, f := range j.Files {
			if f.Kind == "vm" && f.VMID == vm && f.Filename != "" {
				return f.Filename, true
			}
		}
	}
	return "", false
}

// VerifyRestoreBackup restores a backup as a temporary VM and boots it.
func (h *Handler) VerifyRestoreBackup(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil || h.compute == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store or compute backend not initialized")
		return
	}
	id := chi.URLParam(r, "id")
	var req struct {
		VM       string `json:"vm"`
		Filename string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	req.VM = strings.TrimSpace(req.VM)
	if req.Filename == "" {
		if req.VM == "" {
			jsonErr(w, http.StatusBadRequest, "vm or filename is required")
			return
		}
		name, ok := latestJobArchive(h.backupStore.ListJobs(500), id, req.VM)
		if !ok {
			jsonErr(w, http.StatusNotFound, "no successful backup of "+req.VM+" on this target")
			return
		}
		req.Filename = name
	}
	if !backupstore.ValidBackupFilename(req.Filename) {
		jsonErr(w, http.StatusBadRequest, "invalid filename format")
		return
	}
	if req.VM == "" {
		jsonErr(w, http.StatusBadRequest, "vm is required to name the verification")
		return
	}
	if _, busy := runningVerifications.LoadOrStore(req.VM, true); busy {
		jsonErr(w, http.StatusConflict, "a verification of "+req.VM+" is already running")
		return
	}
	t, release, ok := h.useTarget(w, id)
	if !ok {
		runningVerifications.Delete(req.VM)
		return
	}
	go func() {
		defer safego.Recover("backup_verify")
		defer runningVerifications.Delete(req.VM)
		defer release()
		rec := h.runVerifyRestore(context.Background(), t, req.VM, req.Filename)
		_ = h.saveVerifyRecord(rec)
	}()
	jsonResp(w, http.StatusAccepted, map[string]any{
		"status": "verifying", "vm": req.VM, "filename": req.Filename,
	})
}

// VerifyResults returns the last verification of every VM, or of one VM.
func (h *Handler) VerifyResults(w http.ResponseWriter, r *http.Request) {
	dir := h.verifyRecordsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			jsonResp(w, http.StatusOK, map[string]any{"results": []verifyRecord{}})
			return
		}
		jsonErr(w, http.StatusInternalServerError, "read verification records: "+err.Error())
		return
	}
	want := strings.TrimSpace(r.URL.Query().Get("vm"))
	out := make([]verifyRecord, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var rec verifyRecord
		if json.Unmarshal(data, &rec) != nil {
			continue
		}
		if want != "" && rec.VM != want {
			continue
		}
		out = append(out, rec)
	}
	jsonResp(w, http.StatusOK, map[string]any{"results": out})
}

func (h *Handler) saveVerifyRecord(rec verifyRecord) error {
	dir := h.verifyRecordsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := sanitizeVerifyName(rec.VM) + ".json"
	if !filepath.IsLocal(name) {
		return fmt.Errorf("invalid verification record name %q", name)
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), data, 0o600)
}

// ensureVerifyNetwork creates the isolated network used by verifications.
func (h *Handler) ensureVerifyNetwork(ctx context.Context) error {
	nets, err := h.compute.ListNetworks()
	if err != nil {
		return fmt.Errorf("inspect the verification network: %w", err)
	}
	zima := os.Getenv("WEBKVM_ZIMAOS") == "1"
	for _, n := range nets {
		if n.Name != verifyNetworkName {
			continue
		}
		// Forward is also used as a legacy alias for Kind.
		if n.Kind != "isolated" || n.DHCP || (n.Forward != "" && n.Forward != "isolated") || n.External || len(n.Slaves) > 0 {
			return fmt.Errorf("verification network is not isolated")
		}
		if zima && (n.Backend != "libvirt" || !n.Active || n.CIDR != "") {
			return fmt.Errorf("verification requires an active isolated libvirt L2 network")
		}
		return nil
	}
	noDHCP := false
	req := models.CreateNetworkRequest{Name: verifyNetworkName, Kind: "isolated", CIDR: verifyNetworkCIDR, DHCP: &noDHCP}
	if zima {
		// The WebKVM container has no NET_ADMIN. Let libvirt own an
		// addressless switch, without forwarding, DHCP or a host gateway.
		req.Backend = "libvirt"
		req.CIDR = ""
	}
	if _, err = h.compute.CreateNetwork(req); err != nil {
		return fmt.Errorf("create the isolated verification network: %w", err)
	}
	return nil
}

// stageBackupArchive returns a local path for an archive of any kind of target,
// the archive's own name (a PBS run holds several) and what removes the copy.
// Until then the run is not deleted.
func (h *Handler) stageBackupArchive(t backupstore.Target, filename, vm string) (localPath, name string, cleanup func(), err error) {
	release, err := h.backupStore.UseRun(t.ID, filename)
	if err != nil {
		return "", "", nil, err
	}
	defer func() {
		if err != nil {
			release()
			return
		}
		remove := cleanup
		cleanup = func() { remove(); release() }
	}()
	switch t.Type {
	case backupstore.TargetPBS:
		suffix := backupstore.RunSuffixFromFilename(filename)
		dir, picks, remove, err := backupstore.StagePBSRun(t, suffix, h.dataDir())
		if err != nil {
			return "", "", nil, fmt.Errorf("stage PBS backup: %w", err)
		}
		name, err := selectPBSVMArchive(picks, suffix, vm)
		if err != nil {
			remove()
			return "", "", nil, err
		}
		return filepath.Join(dir, name), name, remove, nil
	case backupstore.TargetSFTP, backupstore.TargetS3:
		staged, _, remove, err := backupstore.StageFileForRestore(t, filename, h.dataDir())
		if err != nil {
			return "", "", nil, fmt.Errorf("stage remote backup: %w", err)
		}
		return staged, filename, remove, nil
	}
	return filepath.Join(t.Path, filename), filename, func() {}, nil
}

// runVerifyRestore performs one verification and never returns an error: the
// outcome is recorded instead.
func (h *Handler) runVerifyRestore(ctx context.Context, t backupstore.Target, vm, filename string) (rec verifyRecord) {
	rec = verifyRecord{VM: vm, TargetID: t.ID, Filename: filename, StartedAt: time.Now().UTC()}
	finish := func() verifyRecord {
		rec.EndedAt = time.Now().UTC()
		rec.DurationMS = rec.EndedAt.Sub(rec.StartedAt).Milliseconds()
		return rec
	}
	fail := func(format string, args ...any) verifyRecord {
		rec.Outcome = "failed"
		rec.Error = fmt.Sprintf(format, args...)
		return finish()
	}

	// filename came from the request: keep it a single path segment before any
	// file is opened (the archive name regex already forbids separators).
	if !filepath.IsLocal(filename) || !backupstore.ValidBackupFilename(filename) {
		return fail("invalid backup filename")
	}
	sourcePath, sourceFilename, cleanup, err := h.stageBackupArchive(t, filename, vm)
	if err != nil {
		return fail("%v", err)
	}
	defer cleanup()
	if err := h.backupStore.CheckRestoreChecksum(t.ID, sourceFilename, sourcePath); err != nil {
		return fail("checksum: %v", err)
	}
	plainPath, removePlain, err := backupstore.PlainArchive(t, sourcePath, h.dataDir())
	if err != nil {
		return fail("decrypt: %v", err)
	}
	defer removePlain()
	sourcePath = plainPath
	if err := backupstore.CheckRestoreArchive(sourcePath, sourceFilename); err != nil {
		return fail("archive: %v", err)
	}
	if _, combined := h.compute.(*compute.Combined); combined && compute.IsIncusBackupArchive(sourcePath) {
		rec.Outcome = "unsupported"
		rec.Error = "automatic restore verification supports KVM backups only; restore this container backup manually"
		return finish()
	}
	if err := h.ensureVerifyNetwork(ctx); err != nil {
		return fail("%v", err)
	}

	name := fmt.Sprintf("wkverify-%s-%s", sanitizeVerifyName(vm), time.Now().UTC().Format("20060102-150405"))
	noAuto := false
	opts := compute.ImportOpts{Network: verifyNetworkName, Autostart: &noAuto}
	fi, err := os.Stat(sourcePath)
	if err != nil {
		return fail("stat archive: %v", err)
	}
	uuid, resolved, _, _, err := h.importLocalArchive(
		sourcePath, sourceFilename, fi.Size(), name, config.DiskPoolName, false, opts, vzdump.NetPlan{},
	)
	if err != nil {
		if errors.Is(err, compute.ErrForbidden) {
			rec.Outcome = "unsupported"
			rec.Error = "Automatic verification cannot safely import a privileged archive: " + err.Error()
			return finish()
		}
		return fail("restore as VM: %v", err)
	}
	defer func() {
		h.cleanupVerifyVM(uuid, &rec)
		if rec.CleanupError != "" {
			rec.Outcome = "failed"
		}
	}()
	if err := h.compute.StartDomain(uuid); err != nil {
		return fail("start %s: %v", resolved, err)
	}

	deadline := time.Now().Add(verifyBootTimeout)
	for time.Now().Before(deadline) {
		if info, gerr := h.compute.GetGuestInfo(uuid); gerr == nil && strings.TrimSpace(info.Hostname) != "" {
			rec.AgentAnswered = true
			rec.Outcome = "passed"
			rec.RanForSec = int(time.Since(rec.StartedAt).Seconds())
			return finish()
		}
		select {
		case <-ctx.Done():
			return fail("cancelled")
		case <-time.After(verifyPollEvery):
		}
	}
	// No guest agent: the domain stayed up but nothing inside confirmed the
	// boot, so this is partial, never a pass.
	if dom, derr := h.compute.GetDomain(uuid); derr == nil && dom.State == models.VMStateRunning {
		rec.Outcome = "partial"
		rec.RanForSec = int(time.Since(rec.StartedAt).Seconds())
		rec.Error = "the domain stayed running, but the guest agent did not answer"
		return finish()
	}
	return fail("the restored domain did not stay running")
}

func sanitizeVerifyName(vm string) string {
	vm = strings.TrimSpace(vm)
	if vm == "" {
		return "vm"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			return r
		default:
			return '-'
		}
	}, vm)
}

// cleanupVerifyVM removes the throwaway domain and its disks, then records any
// failure instead of hiding it.
func (h *Handler) cleanupVerifyVM(uuid string, rec *verifyRecord) {
	if uuid == "" {
		return
	}
	d, err := h.compute.GetDomain(uuid)
	if err != nil {
		rec.CleanupError = "inspect verification domain: " + err.Error()
		return
	}
	if d.State != models.VMStateShutoff {
		if err := h.compute.ForceOffDomain(uuid); err != nil {
			rec.CleanupError = "stop verification domain: " + err.Error()
			return
		}
	}
	snapshotVolumes, snapErr := h.compute.SnapshotDiskVolumes(uuid)
	if snapErr != nil {
		rec.CleanupError += "enumerate verification snapshot volumes: " + snapErr.Error() + " "
	}
	if err := h.compute.DeleteDomain(uuid); err != nil {
		rec.CleanupError = "delete the verification domain: " + err.Error()
		return
	}
	for _, disk := range d.Disks {
		if disk.Device != "disk" || disk.Pool == "" || disk.Source == "" || disk.Type == "block" {
			continue
		}
		base := filepath.Base(disk.Source)
		if !filepath.IsLocal(base) || base == "." {
			continue
		}
		if err := h.compute.DeleteStorageVolume(disk.Pool, base); err != nil {
			rec.CleanupError += "delete " + base + ": " + err.Error() + " "
		}
	}
	for _, ref := range snapshotVolumes {
		if ref.Pool == "" || ref.Name == "" || !filepath.IsLocal(ref.Name) || ref.Name == "." {
			continue
		}
		if err := h.compute.DeleteStorageVolume(ref.Pool, ref.Name); err != nil {
			rec.CleanupError += "delete " + ref.Name + ": " + err.Error() + " "
		}
	}

}

// verifiableFiles lists the VM archives of a job that can be verified.
func verifiableFiles(job backupstore.Job) []backupstore.JobFile {
	out := make([]backupstore.JobFile, 0, len(job.Files))
	for _, f := range job.Files {
		if f.Kind == "vm" && f.VMID != "" && f.Filename != "" {
			out = append(out, f)
		}
	}
	return out
}

// verifyScheduledRun restores the run a schedule just produced. It runs in the
// background: a five-minute boot per VM must not block the backup cron.
func (h *Handler) verifyScheduledRun(sc backupstore.Schedule, job backupstore.Job) {
	if h.backupStore == nil || h.compute == nil {
		return
	}
	files := verifiableFiles(job)
	if len(files) == 0 {
		return
	}
	t, release, err := h.backupStore.UseTarget(sc.TargetID)
	if err != nil {
		slog.Warn("backup_verify_schedule", "schedule", sc.ID, "error", err)
		return
	}
	go func() {
		defer safego.Recover("backup_verify_schedule")
		defer release()
		for _, f := range files {
			if _, busy := runningVerifications.LoadOrStore(f.VMID, true); busy {
				continue
			}
			rec := h.runVerifyRestore(context.Background(), t, f.VMID, f.Filename)
			_ = h.saveVerifyRecord(rec)
			runningVerifications.Delete(f.VMID)
		}
	}()
}

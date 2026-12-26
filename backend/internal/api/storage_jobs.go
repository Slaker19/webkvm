package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/models"
	"webkvm/internal/safego"
)

// ---- Job Tracking (thread-safe) ----
var (
	isoJobs = make(map[string]*models.DownloadJob)
	jobsMu  sync.RWMutex

	jobNotifierMu sync.RWMutex
	jobNotifier   func(owner, name, status, detail string)
)

// SetJobNotifier wires terminal-state notifications (browser push, etc.).
// It is set once at startup; nil disables notifications.
func SetJobNotifier(fn func(owner, name, status, detail string)) {
	jobNotifierMu.Lock()
	jobNotifier = fn
	jobNotifierMu.Unlock()
}

func notifyJobDone(owner, name, status, detail string) {
	if owner == "" {
		return
	}
	jobNotifierMu.RLock()
	fn := jobNotifier
	jobNotifierMu.RUnlock()
	if fn != nil {
		fn(owner, name, status, detail)
	}
}

// Job GC policy: finished jobs (completed/error) older than
// jobTTL are purged by a dedicated goroutine every jobSweepInterval.
// queued/running jobs are NEVER purged, no matter how old they get — an
// in-flight download keeps its entry until it reaches a terminal state.
const (
	jobTTL           = 24 * time.Hour
	jobSweepInterval = 5 * time.Minute
)

func storeJob(j *models.DownloadJob) {
	jobsMu.Lock()
	j.UpdatedAt = time.Now().Unix()
	isoJobs[j.ID] = j
	jobsMu.Unlock()
}

func getJob(id string) (models.DownloadJob, bool) {
	jobsMu.RLock()
	defer jobsMu.RUnlock()
	j, ok := isoJobs[id]
	if !ok {
		return models.DownloadJob{}, false
	}
	return *j, true
}

// updateJob records a job's progress. The last argument is the job's
// text for this step; it is filed as the error only when the status
// says the job failed, and as commentary otherwise. Call sites pass
// both kinds of string, and routing every one of them into Error left
// successful jobs looking broken to anything reading that field.
func updateJob(id string, progress float64, status string, text string) {
	updateJobFull(id, progress, status, text, 0, 0, 0, 0)
}

// updateJobError records a failed job together with a stable error code.
func updateJobError(id, code, text string) {
	updateJobErrorAtProgress(id, code, text, -1)
}

func updateJobErrorAtProgress(id, code, text string, progress float64) {
	var owner, name string
	notify := false
	jobsMu.Lock()
	if j, ok := isoJobs[id]; ok {
		wasTerminal := jobTerminal(j.Status)
		j.Status = "error"
		j.Error = text
		j.ErrorCode = code
		appendJobLog(j, text)
		if progress >= 0 {
			j.Progress = progress
		}
		j.UpdatedAt = time.Now().Unix()
		notify = !wasTerminal
		owner, name = j.Owner, j.Name
		if notify {
			snapshot := *j
			go recordJobHistory(snapshot)
		}
	}
	jobsMu.Unlock()
	if notify {
		notifyJobDone(owner, name, "error", text)
	}
}

// codeOf returns the error's machine-readable code if it carries one.
func codeOf(err error) string {
	type coder interface{ Code() string }
	if ce, ok := err.(coder); ok && ce.Code() != "" {
		return ce.Code()
	}
	return diskConflictCode(err)
}

func updateJobFull(id string, progress float64, status string, text string, bytesDone, bytesTotal, speedBps, etaSeconds int64) {
	var owner, name string
	notify := false
	jobsMu.Lock()
	if j, ok := isoJobs[id]; ok {
		wasTerminal := jobTerminal(j.Status)
		j.Progress = progress
		j.Status = status
		if status == "error" {
			j.Error = text
		} else {
			j.Message = text
			// A retry that succeeds must not keep displaying the
			// failure that preceded it.
			j.Error = ""
		}
		appendJobLog(j, text)
		j.UpdatedAt = time.Now().Unix()
		if bytesDone > 0 || bytesTotal > 0 {
			j.BytesDone = bytesDone
			j.BytesTotal = bytesTotal
		}
		if speedBps > 0 {
			j.SpeedBps = speedBps
		}
		if etaSeconds >= 0 {
			j.ETASeconds = etaSeconds
		}
		terminal := status == "completed" || status == "done" || status == "error"
		notify = terminal && !wasTerminal
		owner, name = j.Owner, j.Name
		if notify {
			snapshot := *j
			go recordJobHistory(snapshot)
		}
	}
	jobsMu.Unlock()
	if notify {
		notifyJobDone(owner, name, status, text)
	}
}

// jobTerminal reports whether a status ends a job's lifecycle.
func jobTerminal(status string) bool {
	return status == "completed" || status == "done" || status == "error" || status == "cancelled"
}

// pruneExpiredJobs removes jobs that reached a terminal state
// (completed/error) more than ttl ago. queued/running jobs are never
// touched. Thread-safe. Returns the number of purged jobs.
func pruneExpiredJobs(now time.Time, ttl time.Duration) int {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	cutoff := now.Add(-ttl).Unix()
	n := 0
	for id, j := range isoJobs {
		// Two terminal-status conventions coexist: download/appliance
		// jobs use "completed", while submitJob (clone/snapshot/deploy/
		// probe) uses "done". Purging only "completed"/"error" leaked
		// every "done" job forever — an unbounded map growth.
		terminal := jobTerminal(j.Status)
		if terminal && j.UpdatedAt > 0 && j.UpdatedAt <= cutoff {
			delete(isoJobs, id)
			n++
		}
	}
	return n
}

// StartJobSweeper launches the background garbage collector for finished
// download/appliance jobs. It ticks every interval and purges only
// terminal jobs older than ttl; the loop stops when ctx is cancelled
// (server shutdown). log is optional and receives a single line per run
// that actually purged something.
func StartJobSweeper(ctx context.Context, interval, ttl time.Duration, log func(msg string, args ...any)) {
	go func() {
		defer safego.Recover("job_sweeper")
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				n := pruneExpiredJobs(time.Now(), ttl)
				if n > 0 && log != nil {
					log("jobs_purged", "count", n, "ttl", ttl.String())
				}
			}
		}
	}()
}

// progressReportingWriter wraps dst and reports the cumulative number of
// bytes written via report(n). It lets long-running downloads surface live
// progress to the job tracker instead of jumping from 0% to 100%.
type progressReportingWriter struct {
	w       io.Writer
	total   int64
	written int64
	report  func(n int64)
}

func (p *progressReportingWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.written += int64(n)
	if n > 0 {
		p.report(p.written)
	}
	return n, err
}

func (h *Handler) GetDownloadJob(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	job, ok := getJob(id)
	if !ok {
		jsonErr(w, http.StatusNotFound, "job not found")
		return
	}
	if job.Owner != "" && !h.isJobOwnerOrAdmin(r, job.Owner) {
		jsonErr(w, http.StatusNotFound, "job not found")
		return
	}
	jsonResp(w, http.StatusOK, job)
}

func (h *Handler) ListJobs(w http.ResponseWriter, r *http.Request) {
	jobsMu.RLock()
	defer jobsMu.RUnlock()

	out := make([]models.DownloadJob, 0, len(isoJobs))
	for _, j := range isoJobs {
		if j.Owner != "" && !h.isJobOwnerOrAdmin(r, j.Owner) {
			continue
		}
		out = append(out, *j)
	}
	jsonResp(w, http.StatusOK, map[string]any{"jobs": out})
}

func (h *Handler) isJobOwnerOrAdmin(r *http.Request, owner string) bool {
	if r.Header.Get("X-Role") == models.RoleAdmin {
		return true
	}
	return r.Header.Get("X-User") == owner
}

// ---- Pause / resume / cancel for in-flight downloads ----
//
// A download is a single io.Copy over the response body, so pausing is a
// reader that blocks before each Read and cancelling is closing the body
// to break a read already in flight. No partial range resume: the file is
// deleted on cancel.
var errDownloadCancelled = errors.New("download cancelled")

type downloadControl struct {
	mu        sync.Mutex
	cond      *sync.Cond
	paused    bool
	cancelled bool
	closer    io.Closer
}

var (
	dlMu       sync.Mutex
	dlControls = map[string]*downloadControl{}
)

func registerDownloadControl(id string) *downloadControl {
	c := &downloadControl{}
	c.cond = sync.NewCond(&c.mu)
	dlMu.Lock()
	dlControls[id] = c
	dlMu.Unlock()
	return c
}

func getDownloadControl(id string) *downloadControl {
	dlMu.Lock()
	defer dlMu.Unlock()
	return dlControls[id]
}

func dropDownloadControl(id string) {
	dlMu.Lock()
	delete(dlControls, id)
	dlMu.Unlock()
}

func (c *downloadControl) setCloser(cl io.Closer) {
	c.mu.Lock()
	c.closer = cl
	c.mu.Unlock()
}

func (c *downloadControl) aborted() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cancelled
}

func (c *downloadControl) wait() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.paused && !c.cancelled {
		c.cond.Wait()
	}
	if c.cancelled {
		return errDownloadCancelled
	}
	return nil
}

func (c *downloadControl) pause() {
	c.mu.Lock()
	c.paused = true
	c.mu.Unlock()
}

func (c *downloadControl) resume() {
	c.mu.Lock()
	c.paused = false
	c.cond.Broadcast()
	c.mu.Unlock()
}

func (c *downloadControl) cancel() {
	c.mu.Lock()
	c.cancelled = true
	c.paused = false
	cl := c.closer
	c.cond.Broadcast()
	c.mu.Unlock()
	if cl != nil {
		_ = cl.Close()
	}
}

// updateJobStatus changes only the status/message of a job, preserving the
// progress and byte counters of a paused or cancelled transfer.
func updateJobStatus(id, status, text string) {
	jobsMu.Lock()
	if j, ok := isoJobs[id]; ok {
		j.Status = status
		j.Message = text
		j.UpdatedAt = time.Now().Unix()
	}
	jobsMu.Unlock()
}

func (h *Handler) jobForControl(w http.ResponseWriter, r *http.Request) (string, *downloadControl, bool) {
	id := chi.URLParam(r, "id")
	job, ok := getJob(id)
	if !ok || (job.Owner != "" && !h.isJobOwnerOrAdmin(r, job.Owner)) {
		jsonErr(w, http.StatusNotFound, "job not found")
		return "", nil, false
	}
	ctl := getDownloadControl(id)
	if ctl == nil {
		jsonErr(w, http.StatusConflict, "this job cannot be paused or cancelled")
		return "", nil, false
	}
	return id, ctl, true
}

// PauseDownloadJob handles POST /api/storage/jobs/{id}/pause.
func (h *Handler) PauseDownloadJob(w http.ResponseWriter, r *http.Request) {
	id, ctl, ok := h.jobForControl(w, r)
	if !ok {
		return
	}
	ctl.pause()
	updateJobStatus(id, "paused", "Paused")
	jsonResp(w, http.StatusOK, map[string]string{"status": "paused"})
}

// ResumeDownloadJob handles POST /api/storage/jobs/{id}/resume.
func (h *Handler) ResumeDownloadJob(w http.ResponseWriter, r *http.Request) {
	id, ctl, ok := h.jobForControl(w, r)
	if !ok {
		return
	}
	ctl.resume()
	updateJobStatus(id, "downloading", "")
	jsonResp(w, http.StatusOK, map[string]string{"status": "downloading"})
}

// CancelDownloadJob handles POST /api/storage/jobs/{id}/cancel. The copy
// loop removes the partial file and leaves the job in "cancelled".
func (h *Handler) CancelDownloadJob(w http.ResponseWriter, r *http.Request) {
	id, ctl, ok := h.jobForControl(w, r)
	if !ok {
		return
	}
	ctl.cancel()
	updateJobStatus(id, "cancelling", "Cancelling")
	jsonResp(w, http.StatusAccepted, map[string]string{"status": "cancelling"})
}

// Package audit provides a small append-only JSONL logger for
// security-relevant actions (logins, user changes, VM lifecycle,
// system changes). Records are written one per line to
// {DataDir}/audit.log with 0600 permissions. The file is rotated when
// it exceeds 10 MB.
package audit

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"webkvm/internal/logging"
)

const (
	maxFileBytes = 10 << 20 // 10 MB
	// maxRecordBytes includes the terminating newline.
	maxRecordBytes = 1 << 20
	// maxBackups caps how many rotated audit files are kept before the
	// oldest is dropped. Combined with maxFileBytes this
	// bounds total audit disk usage at ~80 MB regardless of uptime.
	maxBackups = 7
)

type Entry struct {
	Time     string                 `json:"time"`
	User     string                 `json:"user,omitempty"`
	Role     string                 `json:"role,omitempty"`
	Action   string                 `json:"action"`
	Resource string                 `json:"resource,omitempty"`
	IP       string                 `json:"ip,omitempty"`
	Detail   map[string]interface{} `json:"detail,omitempty"`
	Error    string                 `json:"error,omitempty"`
}

type Logger struct {
	mu   sync.Mutex
	path string
	file *os.File
	w    *bufio.Writer
}

func New(path string) (*Logger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	l := &Logger{path: path}
	if err := l.openLocked(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Logger) openLocked() error {
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	l.file = f
	l.w = bufio.NewWriter(f)
	return nil
}

func (l *Logger) rotateIfNeededLocked() error {
	if l.file == nil {
		return l.openLocked()
	}
	info, err := l.file.Stat()
	if err != nil {
		return err
	}
	if info.Size() < maxFileBytes {
		return nil
	}
	return l.rotateLocked()
}

// rotateLocked rotates the current file to .1 and shifts the existing
// backups (.1->.2, .2->.3, …, .N-1->.N), dropping the oldest one beyond
// maxBackups. Durability contract: every buffered entry is
// flushed to the kernel, fsynced to stable storage, and only then is the
// file closed and renamed — a crash or power loss during rotation can
// never drop audit entries that were already acknowledged by Log().
func (l *Logger) rotateLocked() error {
	if l.w != nil {
		if err := l.w.Flush(); err != nil {
			return err
		}
	}
	if err := l.file.Sync(); err != nil {
		return err
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	// Drop the oldest backup first so the shift never overwrites data.
	if err := os.Remove(l.path + "." + strconv.Itoa(maxBackups)); err != nil && !os.IsNotExist(err) {
		return l.reopenAndReturn(err)
	}
	for i := maxBackups - 1; i >= 1; i-- {
		src := l.path + "." + strconv.Itoa(i)
		if _, err := os.Stat(src); err == nil {
			if err := os.Rename(src, l.path+"."+strconv.Itoa(i+1)); err != nil {
				return l.reopenAndReturn(err)
			}
		}
	}
	if err := os.Rename(l.path, l.path+".1"); err != nil {
		return l.reopenAndReturn(err)
	}
	return l.openLocked()
}

// reopenAndReturn reopens the log so the logger stays usable even when a
// rotation step fails (e.g. a transient rename error), then returns the
// original error. The entry that triggered the failed rotation is dropped
// for that call, but future Log() calls keep working instead of silently
// losing every subsequent entry to a closed file descriptor.
func (l *Logger) reopenAndReturn(origErr error) error {
	if err := l.openLocked(); err != nil {
		return origErr
	}
	return origErr
}

// Close flushes, fsyncs and closes the audit log. It is idempotent and
// safe to call more than once. Always call it on shutdown so the last
// buffered entries survive a clean restart.
func (l *Logger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	var firstErr error
	if l.w != nil {
		if err := l.w.Flush(); err != nil {
			firstErr = err
		}
	}
	if err := l.file.Sync(); err != nil {
		if firstErr == nil {
			firstErr = err
		}
	}
	if err := l.file.Close(); err != nil {
		if firstErr == nil {
			firstErr = err
		}
	}
	l.file = nil
	l.w = nil
	return firstErr
}

// Log writes an entry. Safe for concurrent use.
func (l *Logger) Log(e Entry) {
	if l == nil {
		return
	}
	if e.Time == "" {
		e.Time = time.Now().UTC().Format(time.RFC3339)
	}
	record, err := json.Marshal(e)
	if err != nil {
		return
	}
	if len(record) >= maxRecordBytes {
		slog.Warn("audit_record_too_large", "encoded_bytes", len(record)+1)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.rotateIfNeededLocked(); err != nil {
		return
	}
	_, _ = l.w.Write(append(record, '\n'))
	_ = l.w.Flush()
}

// ListOptions filters List's results. All fields are optional; a zero
// value matches everything. Q is a case-insensitive substring match
// across user/role/action/resource/ip/error; User requires an exact
// match; Action is exact, a comma-separated set, or a trailing-dot
// prefix ("vm." matches "vm.start", "vm.delete", ...).
type ListOptions struct {
	Q      string
	User   string
	Action string
}

// List returns entries matching opts, newest first, with offset/limit
// paging applied after filtering (so `total` reflects the filtered
// count, not the whole log). It re-reads the log file(s) from disk on
// every call — audit.log is capped at 10MB by rotation (plus up to
// maxBackups rotated files), so a full parse is cheap even on a
// long-running install.
func (l *Logger) List(opts ListOptions, limit, offset int) (entries []Entry, total int, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w != nil {
		if err := l.w.Flush(); err != nil {
			return nil, 0, err
		}
	}

	var paths []string
	for i := maxBackups; i >= 1; i-- {
		paths = append(paths, l.path+"."+strconv.Itoa(i))
	}
	paths = append(paths, l.path)

	var all []Entry
	for _, p := range paths {
		es, ferr := readEntries(p)
		if ferr != nil && !os.IsNotExist(ferr) {
			return nil, 0, ferr
		}
		all = append(all, es...)
	}
	// Newest first.
	for i, j := 0, len(all)-1; i < j; i, j = i+1, j-1 {
		all[i], all[j] = all[j], all[i]
	}

	q := strings.ToLower(opts.Q)
	filtered := all[:0]
	for _, e := range all {
		if opts.User != "" && e.User != opts.User {
			continue
		}
		if opts.Action != "" && !matchAction(e.Action, opts.Action) {
			continue
		}
		if q != "" && !matchesQ(e, q) {
			continue
		}
		filtered = append(filtered, e)
	}

	total = len(filtered)
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	end := total
	if limit > 0 && offset+limit < total {
		end = offset + limit
	}
	return filtered[offset:end], total, nil
}

// matchAction keeps exact-match semantics for a single value, plus two
// group forms: a trailing dot means prefix ("vm." matches "vm.start",
// "vm.delete", ...) and commas mean an explicit set
// ("vm.start,vm.shutdown"). Segments combine freely.
func matchAction(action, filter string) bool {
	for _, seg := range strings.Split(filter, ",") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if strings.HasSuffix(seg, ".") {
			if strings.HasPrefix(action, seg) {
				return true
			}
			continue
		}
		if action == seg {
			return true
		}
	}
	return false
}

func matchesQ(e Entry, lowerQ string) bool {
	return strings.Contains(strings.ToLower(e.User), lowerQ) ||
		strings.Contains(strings.ToLower(e.Action), lowerQ) ||
		strings.Contains(strings.ToLower(e.Resource), lowerQ) ||
		strings.Contains(strings.ToLower(e.IP), lowerQ) ||
		strings.Contains(strings.ToLower(e.Error), lowerQ)
}

func readEntries(path string) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Entry
	reader := bufio.NewReaderSize(f, maxRecordBytes)
	skipping := false
	for lineNumber := 1; ; {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// Discard chunks through the next newline. Never parse a
			// suffix of an oversized line as a separate audit entry.
			if !skipping {
				slog.Warn("audit_oversized_line_skipped", "path", path, "line", lineNumber)
				skipping = true
			}
			continue
		}
		if err == nil || errors.Is(err, io.EOF) {
			if !skipping && len(line) > 0 {
				var e Entry
				if jerr := json.Unmarshal(line, &e); jerr == nil {
					out = append(out, e)
				}
			}
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			skipping = false
			lineNumber++
			continue
		}
		return nil, err
	}
}

// FromRequest extracts a best-effort user/role/ip tuple from r.
// user and role come from the auth middleware's X-* headers; ip
// comes from logging.ClientIP so the audit log and the structured
// request log always agree on the client IP.
func FromRequest(r *http.Request) (user, role, ip string) {
	user = r.Header.Get("X-User")
	role = r.Header.Get("X-Role")
	ip = logging.ClientIP(r)
	return
}

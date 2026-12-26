// Package audit provides a small append-only JSONL logger for
// security-relevant actions (logins, user changes, VM lifecycle,
// system changes). Records are written one per line to
// {DataDir}/audit.log with 0600 permissions. The file is rotated when
// it exceeds 10 MB.
package audit

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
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
	// Tamper evidence: each entry carries its position and the hash of the
	// previous one, so a deleted, reordered or edited line breaks the chain.
	Seq  int64  `json:"seq,omitempty"`
	Prev string `json:"prev,omitempty"`
	Hash string `json:"hash,omitempty"`
}

type Logger struct {
	mu        sync.Mutex
	path      string
	file      *os.File
	w         *bufio.Writer
	lastSeq   int64
	lastHash  string
	sinceSeal int
	// For the forwarder (forward.go).
	recent []Entry
	wake   chan struct{}
	fwd    forwarder
}

func New(path string) (*Logger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	l := &Logger{path: path, wake: make(chan struct{}, 1)}
	if err := l.openLocked(); err != nil {
		return nil, err
	}
	l.loadTailLocked()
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
	if firstErr == nil {
		l.writeSealLocked()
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

// Log writes an entry. Safe for concurrent use. Each record is chained to
// the previous one (seq + prev hash + own hash), so removing or editing a
// line later is detectable by Verify.
func (l *Logger) Log(e Entry) {
	if l == nil {
		return
	}
	if e.Time == "" {
		e.Time = time.Now().UTC().Format(time.RFC3339)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.rotateIfNeededLocked(); err != nil {
		return
	}
	e.Seq = l.lastSeq + 1
	e.Prev = l.lastHash
	e.Hash = entryHash(e)
	record, err := json.Marshal(e)
	if err != nil {
		return
	}
	if len(record) >= maxRecordBytes {
		slog.Warn("audit_record_too_large", "encoded_bytes", len(record)+1)
		return
	}
	if _, err := l.w.Write(append(record, '\n')); err != nil {
		return
	}
	if err := l.w.Flush(); err != nil {
		return
	}
	l.lastSeq = e.Seq
	l.lastHash = e.Hash
	l.rememberLocked(e)
	l.sinceSeal++
	if l.sinceSeal >= 16 {
		l.writeSealLocked()
		l.sinceSeal = 0
	}
}

// entryHash is the SHA-256 of the entry with its own Hash field empty, so
// any change to time, user, action, resource, IP or detail changes it.
func entryHash(e Entry) string {
	e.Hash = ""
	b, err := json.Marshal(e)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// loadTailLocked seeds the chain from the last chained line of the current
// file so a restart continues the sequence instead of reusing numbers.
func (l *Logger) loadTailLocked() {
	f, err := os.Open(l.path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), maxRecordBytes)
	var last Entry
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Seq > 0 {
			last = e
		}
	}
	if last.Seq > 0 {
		l.lastSeq = last.Seq
		l.lastHash = last.Hash
	}
}

// writeSealLocked records the last chained position outside the log. It is
// the anchor Verify compares against, so truncating the tail of the log
// (the usual way to hide the newest entries) is flagged as missing data.
func (l *Logger) writeSealLocked() {
	if l.lastSeq == 0 {
		return
	}
	b, err := json.Marshal(map[string]any{"seq": l.lastSeq, "hash": l.lastHash})
	if err != nil {
		return
	}
	tmp := l.path + ".seal.tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return
	}
	_ = os.Rename(tmp, l.path+".seal")
}

// Path returns the audit log file path (for verification endpoints).
func (l *Logger) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// VerifyResult is the outcome of a chain check over the active log.
type VerifyResult struct {
	OK        bool   `json:"ok"`
	Checked   int    `json:"checked"`
	BrokenAt  int64  `json:"broken_at,omitempty"`
	Reason    string `json:"reason,omitempty"`
	LastSeq   int64  `json:"last_seq"`
	SealedSeq int64  `json:"sealed_seq,omitempty"`
}

// Verify walks the active audit log and checks the hash chain plus the seal.
// The first chained line seeds the walk, so rotated history is not re-read;
// tail truncation or edits are what this catches.
func Verify(path string) VerifyResult {
	res := VerifyResult{OK: true}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			res.OK = false
			res.Reason = "audit log missing"
		} else {
			res.OK = false
			res.Reason = err.Error()
		}
		return res
	}
	defer f.Close()

	var prevSeq int64
	var prevHash string
	seeded := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), maxRecordBytes)
	for sc.Scan() {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			res.OK = false
			res.Reason = "invalid JSON line"
			return res
		}
		if e.Seq == 0 {
			continue // entries written before chaining existed
		}
		if !seeded {
			seeded = true
		} else if e.Seq != prevSeq+1 || e.Prev != prevHash {
			res.OK = false
			res.BrokenAt = e.Seq
			res.Reason = "chain broken"
			return res
		}
		if e.Hash != entryHash(e) {
			res.OK = false
			res.BrokenAt = e.Seq
			res.Reason = "entry hash mismatch"
			return res
		}
		prevSeq, prevHash = e.Seq, e.Hash
		res.Checked++
	}
	res.LastSeq = prevSeq

	if b, err := os.ReadFile(path + ".seal"); err == nil {
		var seal struct {
			Seq  int64  `json:"seq"`
			Hash string `json:"hash"`
		}
		if json.Unmarshal(b, &seal) == nil {
			res.SealedSeq = seal.Seq
			if seal.Seq > prevSeq {
				res.OK = false
				res.Reason = "entries missing since last seal"
			} else if seal.Seq == prevSeq && seal.Hash != prevHash {
				res.OK = false
				res.Reason = "sealed hash mismatch"
			}
		}
	} else if res.Checked > 0 {
		// Deleting the log's tail and its seal together would otherwise
		// look like a shorter but consistent chain.
		res.OK = false
		res.Reason = "seal missing"
	}
	return res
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
	return decodeEntries(f, path)
}

func decodeEntries(f io.Reader, path string) ([]Entry, error) {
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

package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"

	"webkvm/internal/audit"
	"webkvm/internal/backupcrypt"
	"webkvm/internal/backupfiles"
	"webkvm/internal/backupstore"
	"webkvm/internal/safego"
	"webkvm/internal/sysutil"
)

const (
	// An open VM backup costs its disks in staging and one small appliance VM.
	maxBrowseSessions = 2
	browseOpenTimeout = 2 * time.Hour
)

// browseIdle closes a backup nobody has read from for this long.
var browseIdle = 30 * time.Minute

// openBackupTree is a variable for tests.
var openBackupTree = backupfiles.Open

type browseSession struct {
	id, user, targetID, filename, vm string

	ctx    context.Context
	cancel context.CancelFunc
	timer  *time.Timer

	mu      sync.Mutex
	state   string // opening, ready or failed
	err     error
	tree    backupfiles.Tree
	dir     string
	inUse   int
	closed  bool
	cleanup []func()
}

type backupBrowser struct {
	mu       sync.Mutex
	sessions map[string]*browseSession
	closing  map[*browseSession]bool // closed while they were opening: still at work
}

func newBackupBrowser() *backupBrowser {
	return &backupBrowser{sessions: map[string]*browseSession{}, closing: map[*browseSession]bool{}}
}

func (b *backupBrowser) get(id string) *browseSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sessions[id]
}

// open returns the session of this user and backup, new or already there. ok is false
// when there are too many.
func (b *backupBrowser) open(user, targetID, filename, vm string) (s *browseSession, created, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	live := len(b.closing)
	for id, s := range b.sessions {
		same := s.user == user && s.targetID == targetID && s.filename == filename && s.vm == vm
		if s.failed() {
			// It holds nothing; it only waits for its error to be read.
			if same {
				s.timer.Stop()
				delete(b.sessions, id)
			}
			continue
		}
		if same {
			return s, false, true
		}
		live++
	}
	if live >= maxBrowseSessions {
		return nil, false, false
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	s = &browseSession{id: hex.EncodeToString(id), user: user, targetID: targetID, filename: filename, vm: vm, state: "opening"}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.timer = time.AfterFunc(browseIdle, func() { b.expire(s) })
	b.sessions[s.id] = s
	return s, true, true
}

func (b *backupBrowser) expire(s *browseSession) {
	s.mu.Lock()
	busy := s.inUse > 0 || s.state == "opening"
	s.mu.Unlock()
	if busy {
		s.timer.Reset(browseIdle)
		return
	}
	b.close(s)
}

// close forgets the session and releases what it holds once its last reader
// is gone.
func (b *backupBrowser) close(s *browseSession) {
	b.mu.Lock()
	delete(b.sessions, s.id)
	s.mu.Lock()
	s.closed = true
	if s.state == "opening" {
		b.closing[s] = true
	}
	s.mu.Unlock()
	b.mu.Unlock()
	s.timer.Stop()
	s.cancel()
	s.release()
}

// opened is for when a session is no longer opening.
func (b *backupBrowser) opened(s *browseSession) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.closing, s)
}

// closeTarget closes what is open from a target that is about to change.
func (b *backupBrowser) closeTarget(id string) {
	b.mu.Lock()
	var open []*browseSession
	for _, s := range b.sessions {
		if s.targetID == id {
			open = append(open, s)
		}
	}
	b.mu.Unlock()
	for _, s := range open {
		b.close(s)
	}
}

func (s *browseSession) failed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state == "failed"
}

// release frees the tree and the staged files of a session that is closed or
// failed, when nobody is reading from it.
func (s *browseSession) release() {
	s.mu.Lock()
	over := s.state == "failed" || (s.closed && s.state != "opening")
	if !over || s.inUse > 0 {
		s.mu.Unlock()
		return
	}
	tree, cleanup := s.tree, s.cleanup
	s.tree, s.cleanup = nil, nil
	s.mu.Unlock()
	if tree != nil {
		tree.Close()
	}
	for i := len(cleanup) - 1; i >= 0; i-- {
		cleanup[i]()
	}
}

// use hands out the tree until done is called.
func (s *browseSession) use() (tree backupfiles.Tree, done func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.state != "ready" {
		return nil, nil, false
	}
	s.inUse++
	s.timer.Reset(browseIdle)
	return s.tree, func() {
		s.mu.Lock()
		s.inUse--
		s.mu.Unlock()
		s.release()
	}, true
}

func (s *browseSession) info() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{"id": s.id, "state": s.state, "target_id": s.targetID, "filename": s.filename}
	if s.err != nil {
		out["error"], out["code"] = s.err.Error(), browseCode(s.err)
		var several *pbsSeveralVMsError
		if errors.As(s.err, &several) {
			out["code"], out["choices"] = "browse_pick_vm", several.names
		}
	}
	return out
}

func browseCode(err error) string {
	for code, target := range map[string]error{
		"guestfs_missing":     backupfiles.ErrNoGuestfs,
		"no_filesystem":       backupfiles.ErrNoFilesystem,
		"browse_unsupported":  backupfiles.ErrUnsupported,
		"path_not_found":      backupfiles.ErrNotFound,
		"browse_no_space":     backupfiles.ErrNoSpace,
		"backup_passphrase":   backupcrypt.ErrPassphrase,
		"backup_no_key":       backupcrypt.ErrNoPassphrase,
		"backup_file_missing": os.ErrNotExist,
		"share_down":          backupstore.ErrShareDown,
		"target_not_found":    backupstore.ErrTargetNotFound,
	} {
		if errors.Is(err, target) {
			return code
		}
	}
	if errors.Is(err, backupstore.ErrDiskFull) {
		return "browse_no_space"
	}
	return "browse_failed"
}

func browseError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch code := browseCode(err); code {
	case "path_not_found":
		status = http.StatusNotFound
	case "browse_no_space":
		status = http.StatusInsufficientStorage
	}
	jsonErrCode(w, status, browseCode(err), err.Error())
}

// OpenBackupBrowse starts reading a backup; the client polls the session until
// it is ready. POST /api/backup/browse {target_id, filename, vm}
func (h *Handler) OpenBackupBrowse(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil || h.browse == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	var req struct {
		TargetID string `json:"target_id"`
		Filename string `json:"filename"`
		VM       string `json:"vm"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	t, ok := h.backupStore.GetTarget(req.TargetID)
	if !ok {
		jsonErr(w, http.StatusNotFound, "target not found")
		return
	}
	// The name becomes a path: one segment, in the shape of an archive. PBS
	// lists runs, of which only the identifier is used.
	valid := filepath.IsLocal(req.Filename) && backupstore.ValidBackupFilename(req.Filename)
	if t.Type == backupstore.TargetPBS {
		valid = backupstore.RunSuffixFromFilename(req.Filename) != ""
	}
	if !valid {
		jsonErr(w, http.StatusBadRequest, "invalid filename format")
		return
	}
	if t.Type != backupstore.TargetPBS {
		req.VM = ""
	}
	user, _, _ := audit.FromRequest(r)
	s, created, ok := h.browse.open(user, t.ID, req.Filename, req.VM)
	if !ok {
		jsonErrCode(w, http.StatusConflict, "browse_busy", "too many backups are open; close one first")
		return
	}
	if created {
		if h.audit != nil {
			h.audit.Log(auditFor(r, "backup.browse", t.ID, map[string]any{"filename": req.Filename}))
		}
		go h.openBrowseSession(s)
	}
	jsonResp(w, http.StatusAccepted, s.info())
}

func (h *Handler) openBrowseSession(s *browseSession) {
	err := errors.New("the backup could not be read")
	defer func() {
		s.mu.Lock()
		s.state, s.err = "ready", err
		if err != nil {
			s.state = "failed"
			slog.Warn("open backup for browsing", "target", s.targetID, "filename", s.filename, "error", err)
		}
		s.mu.Unlock()
		h.browse.opened(s)
		s.release()
	}()
	defer safego.Recover("backup_browse")
	ctx, cancel := context.WithTimeout(s.ctx, browseOpenTimeout)
	defer cancel()
	err = h.openBrowseTree(ctx, s)
}

func (h *Handler) openBrowseTree(ctx context.Context, s *browseSession) error {
	keep := func(f func()) {
		s.mu.Lock()
		s.cleanup = append(s.cleanup, f)
		s.mu.Unlock()
	}
	t, release, err := h.backupStore.UseTarget(s.targetID)
	if err != nil {
		return err
	}
	archive, name, remove, err := h.stageBackupArchive(t, s.filename, s.vm)
	if err != nil {
		release()
		return err
	}
	unstage := sync.OnceFunc(func() { remove(); release() })
	keep(unstage)
	if err := h.backupStore.CheckRestoreChecksum(t.ID, name, archive); err != nil {
		return err
	}
	dir, removeDir, err := backupstore.PrivateStaging(t, h.dataDir())
	if err != nil {
		return err
	}
	keep(removeDir)
	images := filepath.Join(dir, "disks")
	if err := os.Mkdir(images, 0o700); err != nil {
		return err
	}
	open := func() (io.ReadCloser, error) { return backupstore.OpenArchive(t, archive) }
	tree, err := openBackupTree(ctx, open, name, images, sysutil.DefaultRunner)
	if err != nil {
		return err
	}
	if !tree.NeedsArchive() {
		unstage()
	}
	s.mu.Lock()
	s.tree, s.dir = tree, dir
	s.mu.Unlock()
	return nil
}

func (h *Handler) browseSession(w http.ResponseWriter, r *http.Request) *browseSession {
	if h.browse != nil {
		user, _, _ := audit.FromRequest(r)
		if s := h.browse.get(chiURLParam(r, "sid")); s != nil && s.user == user {
			return s
		}
	}
	jsonErrCode(w, http.StatusNotFound, "browse_closed", "this backup is no longer open")
	return nil
}

// GetBackupBrowse tells whether the backup is ready.
func (h *Handler) GetBackupBrowse(w http.ResponseWriter, r *http.Request) {
	if s := h.browseSession(w, r); s != nil {
		jsonResp(w, http.StatusOK, s.info())
	}
}

// CloseBackupBrowse releases the session.
func (h *Handler) CloseBackupBrowse(w http.ResponseWriter, r *http.Request) {
	if s := h.browseSession(w, r); s != nil {
		h.browse.close(s)
		jsonResp(w, http.StatusOK, map[string]string{"status": "closed"})
	}
}

// browseTree resolves the session, the path and a context that ends with
// either the request or the session.
func (h *Handler) browseTree(w http.ResponseWriter, r *http.Request) (s *browseSession, tree backupfiles.Tree, name string, ctx context.Context, done func(), ok bool) {
	if s = h.browseSession(w, r); s == nil {
		return
	}
	name, err := backupfiles.Clean(r.URL.Query().Get("path"))
	if err != nil {
		browseError(w, err)
		return
	}
	tree, release, ready := s.use()
	if !ready {
		jsonErrCode(w, http.StatusConflict, "browse_not_ready", "this backup is not ready")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(s.ctx, cancel)
	return s, tree, name, ctx, func() { stop(); cancel(); release() }, true
}

// ListBackupBrowse lists one directory. GET .../files?path=
func (h *Handler) ListBackupBrowse(w http.ResponseWriter, r *http.Request) {
	_, tree, name, ctx, done, ok := h.browseTree(w, r)
	if !ok {
		return
	}
	defer done()
	entries, truncated, err := tree.List(ctx, name)
	if err != nil {
		browseError(w, err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]any{"path": name, "entries": entries, "truncated": truncated})
}

// DownloadBackupBrowse sends a file, or a directory as a tar.
// GET .../download?path=
func (h *Handler) DownloadBackupBrowse(w http.ResponseWriter, r *http.Request) {
	s, tree, name, ctx, done, ok := h.browseTree(w, r)
	if !ok {
		return
	}
	defer done()
	withoutWriteTimeout(w)
	tmp, err := os.MkdirTemp(s.dir, "out-")
	if err != nil {
		browseError(w, err)
		return
	}
	defer os.RemoveAll(tmp)
	dest := filepath.Join(tmp, "data")
	isDir, err := tree.Fetch(ctx, name, dest)
	if err != nil {
		browseError(w, err)
		return
	}
	f, err := os.Open(dest)
	if err != nil {
		browseError(w, fmt.Errorf("read extracted file: %w", err))
		return
	}
	defer f.Close()
	base := path.Base(name)
	if base == "/" {
		base = "backup"
	}
	if isDir {
		base += ".tar"
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "backup.file_download", s.targetID, map[string]any{"filename": s.filename, "path": name}))
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": base}))
	http.ServeContent(w, r, "", time.Time{}, f)
}

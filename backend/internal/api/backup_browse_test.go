package api

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/backupcrypt"
	"webkvm/internal/backupfiles"
	"webkvm/internal/backupstore"
	"webkvm/internal/config"
	"webkvm/internal/sysutil"
)

const (
	browseArchive  = "webkvm-host-20260625T120000.000000000Z-deadbe-web.tar.gz"
	browseArchive2 = "webkvm-host-20260625T120000.000000000Z-deadbf-web.tar.gz"
	browseArchive3 = "webkvm-host-20260625T120000.000000000Z-deadc0-web.tar.gz"
	browseKey      = "una clave bien larga"
)

type browseFixture struct {
	t      *testing.T
	h      *Handler
	r      chi.Router
	target backupstore.Target
	data   string
}

func newBrowseFixture(t *testing.T) *browseFixture {
	t.Helper()
	data, dest := t.TempDir(), t.TempDir()
	store, err := backupstore.New(data)
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.CreateTargetOpts("local", dest, backupstore.TargetLocal, "all", nil,
		backupstore.TargetOptions{EncryptionKey: browseKey})
	if err != nil {
		t.Fatal(err)
	}
	f := &browseFixture{t: t, target: target, data: data,
		h: &Handler{backupStore: store, cfg: &config.Config{DataDir: data}, browse: newBackupBrowser()}}
	r := chi.NewRouter()
	r.Post("/browse", f.h.OpenBackupBrowse)
	r.Get("/browse/{sid}", f.h.GetBackupBrowse)
	r.Delete("/browse/{sid}", f.h.CloseBackupBrowse)
	r.Get("/browse/{sid}/files", f.h.ListBackupBrowse)
	r.Get("/browse/{sid}/download", f.h.DownloadBackupBrowse)
	f.r = r
	return f
}

func (f *browseFixture) do(method, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	f.r.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	return rec
}

func (f *browseFixture) open(filename string) (int, map[string]any) {
	rec := f.do(http.MethodPost, "/browse", `{"target_id":"`+f.target.ID+`","filename":"`+filename+`"}`)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (f *browseFixture) wait(id any) map[string]any {
	f.t.Helper()
	for range 500 {
		out := map[string]any{}
		_ = json.Unmarshal(f.do(http.MethodGet, "/browse/"+id.(string), "").Body.Bytes(), &out)
		if out["state"] != "opening" {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatal("the backup never opened")
	return nil
}

func (f *browseFixture) staging() []string {
	left, _ := filepath.Glob(filepath.Join(f.data, "backup-staging", "*"))
	return left
}

// wantNoStaging waits for the staged files to go: the session goroutine
// removes them just after the state change or the close a test can see.
func (f *browseFixture) wantNoStaging() {
	f.t.Helper()
	left := f.staging()
	for deadline := time.Now().Add(5 * time.Second); len(left) != 0 && time.Now().Before(deadline); left = f.staging() {
		time.Sleep(5 * time.Millisecond)
	}
	if len(left) != 0 {
		f.t.Errorf("staging left behind: %v", left)
	}
}

type fakeTree struct {
	fetching, closed chan struct{}
}

func (t *fakeTree) List(context.Context, string) ([]backupfiles.Entry, bool, error) {
	return nil, false, backupfiles.ErrNotFound
}
func (t *fakeTree) Fetch(ctx context.Context, _, _ string) (bool, error) {
	close(t.fetching)
	<-ctx.Done()
	return false, ctx.Err()
}
func (t *fakeTree) NeedsArchive() bool { return false }
func (t *fakeTree) Close()             { close(t.closed) }

func stubBrowseOpen(t *testing.T, fn func(ctx context.Context) (backupfiles.Tree, error)) {
	prev := openBackupTree
	openBackupTree = func(ctx context.Context, _ backupfiles.OpenFunc, _, _ string, _ sysutil.CommandRunner) (backupfiles.Tree, error) {
		return fn(ctx)
	}
	t.Cleanup(func() { openBackupTree = prev })
}

func TestBrowseEncryptedContainerBackup(t *testing.T) {
	f := newBrowseFixture(t)
	out, err := os.Create(filepath.Join(f.target.Path, browseArchive))
	if err != nil {
		t.Fatal(err)
	}
	enc, err := backupcrypt.NewWriter(out, browseKey)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(enc)
	tw := tar.NewWriter(gz)
	for _, dir := range []string{"backup", "backup/container/rootfs", "backup/container/rootfs/etc"} {
		_ = tw.WriteHeader(&tar.Header{Name: dir + "/", Typeflag: tar.TypeDir, Mode: 0o755})
	}
	for _, m := range [][2]string{{"backup/index.yaml", "x"}, {"backup/container/rootfs/etc/mi \"config\".txt", "hola"}} {
		_ = tw.WriteHeader(&tar.Header{Name: m[0], Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(m[1]))})
		_, _ = io.WriteString(tw, m[1])
	}
	if err := errors.Join(tw.Close(), gz.Close(), enc.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}

	code, s := f.open(browseArchive)
	if code != http.StatusAccepted {
		t.Fatalf("open: %d %v", code, s)
	}
	if got := f.wait(s["id"]); got["state"] != "ready" {
		t.Fatalf("session = %v", got)
	}
	if _, again := f.open(browseArchive); again["id"] != s["id"] {
		t.Error("opening the same backup twice made two sessions")
	}
	base := "/browse/" + s["id"].(string)
	if rec := f.do(http.MethodGet, base+"/files?path=/etc", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"size":4`) {
		t.Errorf("list: %d %s", rec.Code, rec.Body)
	}
	rec := f.do(http.MethodGet, base+"/download?path="+url.QueryEscape(`/etc/mi "config".txt`), "")
	if rec.Code != 200 || rec.Body.String() != "hola" {
		t.Errorf("download: %d %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename="mi \"config\".txt"` {
		t.Errorf("Content-Disposition = %s", got)
	}
	if rec := f.do(http.MethodGet, base+"/download?path=/etc", ""); !strings.Contains(rec.Header().Get("Content-Disposition"), "etc.tar") {
		t.Errorf("folder: %d %v", rec.Code, rec.Header())
	}
	for _, p := range []string{"/../../../etc/passwd", "/nope"} {
		if rec := f.do(http.MethodGet, base+"/download?path="+p, ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	other := httptest.NewRequest(http.MethodGet, base+"/files?path=/", nil)
	other.Header.Set("X-User", "otra")
	rec = httptest.NewRecorder()
	if f.r.ServeHTTP(rec, other); rec.Code != http.StatusNotFound {
		t.Errorf("another user read the session: %d", rec.Code)
	}
	if rec := f.do(http.MethodDelete, base, ""); rec.Code != http.StatusOK {
		t.Errorf("close: %d", rec.Code)
	}
	if rec := f.do(http.MethodGet, base+"/files", ""); rec.Code != http.StatusNotFound {
		t.Errorf("closed session: %d", rec.Code)
	}
	f.wantNoStaging()
}

func TestBrowseRejectsBadRequests(t *testing.T) {
	f := newBrowseFixture(t)
	for _, name := range []string{"../" + browseArchive, "a/" + browseArchive, "/etc/passwd", ""} {
		if code, out := f.open(name); code != http.StatusBadRequest {
			t.Errorf("%q: %d %v", name, code, out)
		}
	}
	if rec := f.do(http.MethodPost, "/browse", `{"target_id":"nope","filename":"`+browseArchive+`"}`); rec.Code != http.StatusNotFound {
		t.Errorf("unknown target: %d", rec.Code)
	}
}

func TestBrowsePBSRunWithSeveralVMsOffersThem(t *testing.T) {
	const suffix = "20260625T120000.000000000Z-deadbe"
	_, err := selectPBSVMArchive([]string{
		"webkvm-host-" + suffix + "-web.tar.zst", "webkvm-host-" + suffix + "-db.tar.zst", "webkvm-host-" + suffix + "-config.tar.zst",
	}, suffix, "")
	s := &browseSession{state: "failed", err: err}
	if info := s.info(); info["code"] != "browse_pick_vm" || !slices.Equal(info["choices"].([]string), []string{"web", "db"}) {
		t.Fatalf("session = %v", info)
	}
}

func TestBrowseFailuresFreeTheSlot(t *testing.T) {
	f := newBrowseFixture(t)
	for _, name := range []string{browseArchive, browseArchive2, browseArchive3, browseArchive} {
		code, s := f.open(name) // the files do not exist
		if code != http.StatusAccepted {
			t.Fatalf("%s: %d %v", name, code, s)
		}
		if got := f.wait(s["id"]); got["state"] != "failed" || got["code"] != "backup_file_missing" {
			t.Fatalf("session = %v", got)
		}
	}
	stubBrowseOpen(t, func(context.Context) (backupfiles.Tree, error) { return nil, backupfiles.ErrNoGuestfs })
	if err := os.WriteFile(filepath.Join(f.target.Path, browseArchive), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, s := f.open(browseArchive)
	if got := f.wait(s["id"]); got["code"] != "guestfs_missing" {
		t.Fatalf("session = %v", got)
	}
	f.wantNoStaging()
}

func TestBrowseLimitCloseAndIdle(t *testing.T) {
	prev := browseIdle
	browseIdle = time.Hour
	t.Cleanup(func() { browseIdle = prev })
	f := newBrowseFixture(t)
	for _, name := range []string{browseArchive, browseArchive2, browseArchive3} {
		if err := os.WriteFile(filepath.Join(f.target.Path, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tree := &fakeTree{fetching: make(chan struct{}), closed: make(chan struct{})}
	stubBrowseOpen(t, func(context.Context) (backupfiles.Tree, error) { return tree, nil })
	_, first := f.open(browseArchive)
	f.wait(first["id"])

	// Closed while it is still opening: the tree is released when it arrives.
	late := &fakeTree{fetching: make(chan struct{}), closed: make(chan struct{})}
	stubBrowseOpen(t, func(ctx context.Context) (backupfiles.Tree, error) { <-ctx.Done(); return late, nil })
	_, second := f.open(browseArchive2)
	if code, out := f.open(browseArchive3); code != http.StatusConflict || out["code"] != "browse_busy" {
		t.Fatalf("third backup: %d %v", code, out)
	}
	if rec := f.do(http.MethodGet, "/browse/"+second["id"].(string)+"/files", ""); rec.Code != http.StatusConflict {
		t.Errorf("list while opening: %d", rec.Code)
	}
	f.do(http.MethodDelete, "/browse/"+second["id"].(string), "")
	<-late.closed

	// Closing stops a download, and only then lets go of the tree.
	result := make(chan int)
	go func() {
		result <- f.do(http.MethodGet, "/browse/"+first["id"].(string)+"/download?path=/x", "").Code
	}()
	<-tree.fetching
	s := f.h.browse.get(first["id"].(string))
	f.h.browse.expire(s) // idle timer during a download: not idle
	if f.h.browse.get(s.id) == nil {
		t.Fatal("a session in use expired")
	}
	f.do(http.MethodDelete, "/browse/"+s.id, "")
	if code := <-result; code != http.StatusInternalServerError {
		t.Errorf("interrupted download: %d", code)
	}
	<-tree.closed
	f.wantNoStaging()

	idle := &fakeTree{fetching: make(chan struct{}), closed: make(chan struct{})}
	stubBrowseOpen(t, func(context.Context) (backupfiles.Tree, error) { return idle, nil })
	_, third := f.open(browseArchive3)
	f.wait(third["id"])
	f.h.browse.expire(f.h.browse.get(third["id"].(string)))
	<-idle.closed
}

// Closing a backup that is still being read does not free its place: the work goes on.
func TestBrowseLimitCountsWhatIsStillOpening(t *testing.T) {
	b := newBackupBrowser()
	var last *browseSession
	for i := range maxBrowseSessions {
		s, _, ok := b.open("alvin", "t", string(rune('a'+i)), "")
		if !ok {
			t.Fatal("no place for", i)
		}
		b.close(s)
		last = s
	}
	if _, _, ok := b.open("alvin", "t", "z", ""); ok {
		t.Fatal("opened one more than the limit")
	}
	b.opened(last)
	s, _, ok := b.open("alvin", "t", "z", "")
	if !ok {
		t.Fatal("the place was not freed")
	}
	b.close(s)
}

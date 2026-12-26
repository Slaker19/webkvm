package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"webkvm/internal/backupstore"
)

func TestPBSTargetCreateListAndTest(t *testing.T) {
	dir := t.TempDir()
	s, err := backupstore.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{backupStore: s}
	client := filepath.Join(dir, "client")
	if err := os.WriteFile(client, []byte("#!/bin/sh\n[ \"$1 $2 $3\" = 'snapshot list host/webkvm' ] || exit 1\n[ \"$PBS_PASSWORD\" = 'secret-password' ] || exit 2\nprintf '[]'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEBKVM_PBS_CLIENT", client)
	body := `{"name":"pbs","type":"pbs","repository":"user@pbs@host:store","password":"secret-password","encryption_key":"secret-key"}`
	rec := httptest.NewRecorder()
	h.CreateBackupTarget(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var target backupstore.Target
	if err := json.Unmarshal(rec.Body.Bytes(), &target); err != nil {
		t.Fatal(err)
	}
	route := chi.NewRouteContext()
	route.URLParams.Add("id", target.ID)
	update := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(`{"namespace":"other","encryption_key":"new-key"}`))
	update = update.WithContext(context.WithValue(update.Context(), chi.RouteCtxKey, route))
	rec = httptest.NewRecorder()
	h.UpdateBackupTarget(rec, update)
	if rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	stored, _ := s.GetTarget(target.ID)
	if stored.Namespace != "other" || stored.Secret.Password != "secret-password" || stored.Secret.EncryptionKey != "new-key" {
		t.Fatal("update did not preserve and replace credentials")
	}
	rec = httptest.NewRecorder()
	h.ListBackupTargets(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "secret-password") || strings.Contains(rec.Body.String(), "secret-key") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h.TestBackupTarget(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(body)))
	var result struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK || !result.OK {
		t.Fatalf("test: %d %s (%v)", rec.Code, rec.Body, err)
	}
}

func TestSelectPBSVMArchive(t *testing.T) {
	suffix := "20261210T123456.123456789Z-abcdef"
	prefix := "webkvm-host-" + suffix + "-"
	files := []string{prefix + "config.tar.zst", prefix + "alpha.tar.zst", prefix + "beta.tar.gz"}
	if got, err := selectPBSVMArchive(files, suffix, "beta"); err != nil || got != files[2] {
		t.Fatalf("named selection: %q %v", got, err)
	}
	if _, err := selectPBSVMArchive(files, suffix, ""); err == nil {
		t.Fatal("ambiguous selection succeeded")
	}
	if got, err := selectPBSVMArchive(files[:2], suffix, ""); err != nil || got != files[1] {
		t.Fatalf("single selection: %q %v", got, err)
	}
	if _, err := selectPBSVMArchive(files, suffix, "bet"); err == nil {
		t.Fatal("partial name matched")
	}
}

// The new name must not have to match the archived one.
func TestRestorePBSArchive(t *testing.T) {
	suffix := "20261210T123456.123456789Z-abcdef"
	prefix := "webkvm-host-" + suffix + "-"
	files := []string{prefix + "config.tar.zst", prefix + "alpha.tar.zst", prefix + "beta.tar.gz"}
	for _, tc := range []struct{ vm, name, want string }{
		{"beta", "copy", files[2]},
		{"", "alpha", files[1]},
	} {
		if got, err := restorePBSArchive(files, suffix, tc.vm, tc.name); err != nil || got != tc.want {
			t.Errorf("%+v: %q %v", tc, got, err)
		}
	}
	if got, err := restorePBSArchive(files[:2], suffix, "", "copy"); err != nil || got != files[1] {
		t.Errorf("only VM of the run: %q %v", got, err)
	}
	_, err := restorePBSArchive(files, suffix, "", "copy")
	rec := httptest.NewRecorder()
	pbsPickErr(rec, err)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"choices":["alpha","beta"]`) || !strings.Contains(rec.Body.String(), "restore_pick_vm") {
		t.Errorf("choices: %d %s", rec.Code, rec.Body)
	}
}

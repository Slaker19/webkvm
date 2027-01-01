package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"webkvm/internal/models"
	"webkvm/internal/user"
)

func TestUpdateMyPreferences(t *testing.T) {
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	dir := t.TempDir()
	us, err := user.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{userStore: us}
	put := func(caller, body string) int {
		req := httptest.NewRequest(http.MethodPut, "/api/users/me/preferences", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if caller != "" {
			req.Header.Set("X-User", caller)
		}
		rr := httptest.NewRecorder()
		h.UpdateMyPreferences(rr, req)
		return rr.Code
	}
	for _, c := range []struct {
		caller, body string
		want         int
	}{
		{"", `{"console_keyboard":"es"}`, http.StatusUnauthorized},
		{"admin", `{}`, http.StatusBadRequest},
		{"admin", `{"console_keyboard":"xx"}`, http.StatusBadRequest},
		{"nobody", `{"console_keyboard":"es"}`, http.StatusNotFound},
		{"admin", `{"console_keyboard":"es"}`, http.StatusOK},
	} {
		if got := put(c.caller, c.body); got != c.want {
			t.Fatalf("%q %s = %d, want %d", c.caller, c.body, got, c.want)
		}
	}
	again, err := user.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	u, err := again.Get("admin")
	if err != nil || u.ToResponse().ConsoleKeyboard != "es" {
		t.Fatalf("after a restart = %+v, %v", u, err)
	}
	// An older node does not know the field: it must not reach it.
	for _, r := range again.SyncRecords() {
		if r.ConsoleKeyboard != "" {
			t.Fatal("the keyboard is local to the node")
		}
	}
	if got := put("admin", `{"console_keyboard":""}`); got != http.StatusOK {
		t.Fatalf("clear = %d", got)
	}
}

func TestConsoleKeymapIsTheFrontendCopy(t *testing.T) {
	embedded, err := staticFS.ReadFile("keymap.mjs")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range models.ConsoleKeyboards {
		if !bytes.Contains(embedded, []byte("{ id: '"+id+"',")) {
			t.Errorf("keymap.mjs has no layout %q", id)
		}
	}
	if n := bytes.Count(embedded, []byte("{ id: '")); n != len(models.ConsoleKeyboards) {
		t.Errorf("keymap.mjs offers %d layouts, the API accepts %d", n, len(models.ConsoleKeyboards))
	}
	source, err := os.ReadFile("../../../frontend/src/lib/utils/consoleKeymap.js")
	if err != nil {
		t.Skip("no frontend sources here")
	}
	if !bytes.Equal(source, embedded) {
		t.Fatal("copy frontend/src/lib/utils/consoleKeymap.js to backend/internal/api/keymap.mjs")
	}
}

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func renderConsolePage(t *testing.T) (*httptest.ResponseRecorder, string) {
	t.Helper()
	return renderConsolePageAt(t, "/console/vm1")
}

func renderConsolePageAt(t *testing.T, path string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	h := &Handler{}
	r := chi.NewRouter()
	r.Get("/console/{id}", h.ConsolePage)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	return rr, rr.Body.String()
}

// syncClipToHost attempts a direct clipboard write first (for Chrome/Edge with
// permission) and falls back to the Copy/Dismiss banner when the browser
// rejects background writes.
func TestConsolePage_GuestClipboardAutoWritesWithBannerFallback(t *testing.T) {
	_, body := renderConsolePage(t)

	if !strings.Contains(body, `id="clip-banner"`) || !strings.Contains(body, `id="clip-banner-copy"`) {
		t.Fatal("copy banner missing")
	}
	start := strings.Index(body, "function syncClipToHost")
	if start < 0 {
		t.Fatal("syncClipToHost missing")
	}
	end := strings.Index(body[start:], "\n}\n")
	if end < 0 {
		t.Fatal("cannot delimit syncClipToHost")
	}
	fn := body[start : start+end]
	if !strings.Contains(fn, "navigator.clipboard.writeText") {
		t.Fatal("syncClipToHost must attempt direct clipboard write")
	}
	if !strings.Contains(fn, "showClipBanner") {
		t.Fatal("syncClipToHost must fall back to showClipBanner on rejection")
	}
}

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestDecodedPathGivesTheRealName(t *testing.T) {
	r := chi.NewRouter()
	r.Use(decodedPath)
	got := ""
	r.Get("/isos/{name}", func(_ http.ResponseWriter, r *http.Request) { got = chi.URLParam(r, "name") })
	for path, want := range map[string]string{
		"/isos/Win%20(1).iso":    "Win (1).iso",
		"/isos/a%20b.iso":        "a b.iso",
		"/isos/52%3A54%3A00!":    "52:54:00!",
		"/isos/..%2F..%2Fetc":    "..%2F..%2Fetc",
		"/isos/100%25%20(x).iso": "100% (x).iso",
		"/isos/plain.iso":        "plain.iso",
	} {
		got = ""
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
		if got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
}

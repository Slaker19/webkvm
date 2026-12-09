package incus

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	incusclient "github.com/lxc/incus/v7/client"

	"webkvm/internal/compute"
)

func TestDeleteSnapshotRejectsInvalidPathSegment(t *testing.T) {
	// No SDK method is wired: validation must reject these before any call.
	b := newIncusBackend(struct{ incusclient.InstanceServer }{}, "")
	for _, id := range []string{"", ".", "..", "nested/name", `nested\name`, "%2e"} {
		if _, err := b.DeleteSnapshot("guest", id); !errors.Is(err, compute.ErrInvalidInput) {
			t.Errorf("DeleteSnapshot(%q): got %v, want invalid input", id, err)
		}
	}
}

func TestBlockSnapshotRedirects(t *testing.T) {
	for _, tc := range []struct {
		method string
		path   string
		allow  bool
	}{
		{http.MethodGet, "/1.0/instances/guest/snapshots/daily.1", false},
		{http.MethodDelete, "/1.0/instances/guest/snapshots/daily.1", false},
		{http.MethodGet, "/1.0/instances/guest/snapshots", true},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/healthz" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				http.Redirect(w, r, "/healthz", http.StatusTemporaryRedirect)
			}))
			defer srv.Close()

			client := srv.Client()
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return nil }
			blockSnapshotRedirects(client)
			req, err := http.NewRequest(tc.method, srv.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if tc.allow {
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusNoContent {
					t.Fatalf("redirect status = %d, want %d", resp.StatusCode, http.StatusNoContent)
				}
			} else if err == nil || resp == nil || resp.StatusCode != http.StatusTemporaryRedirect {
				if err == nil {
					resp.Body.Close()
				}
				t.Fatalf("expected redirect refusal, got response %v, error %v", resp, err)
			}
		})
	}
}

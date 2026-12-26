package api

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFailedExportIsNotACompleteDownload(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		err  error
		code int
		cut  bool
	}{
		{name: "complete", body: "archive", code: http.StatusOK},
		{name: "fails before the first byte", err: errors.New("not enough free space"), code: http.StatusInternalServerError},
		{name: "fails halfway", body: "arch", err: errors.New("disk vanished"), code: http.StatusOK, cut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &Handler{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Disposition", `attachment; filename="vm.tar.zst"`)
				h.streamLibvirtWrite(w, r, func(pw io.Writer) error {
					_, _ = io.WriteString(pw, tc.body)
					return tc.err
				})
			}))
			defer srv.Close()
			res, err := srv.Client().Get(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if res.StatusCode != tc.code || (err != nil) != tc.cut {
				t.Errorf("status %d, read error %v", res.StatusCode, err)
			}
			if tc.code != http.StatusOK && (!strings.Contains(string(body), tc.err.Error()) || res.Header.Get("Content-Disposition") != "") {
				t.Errorf("error response: %q %v", body, res.Header)
			}
		})
	}
}

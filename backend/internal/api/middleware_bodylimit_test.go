package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"webkvm/internal/auth"
	"webkvm/internal/config"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

// TestLimitRequestBodyCapsJSONHandlers reproduces a measured DoS.
//
// Handlers all over the API call json.NewDecoder(r.Body).Decode(&req)
// with no bound, and there was no global cap. Verified against the live
// backend: a single 200 MB POST to /api/nodes — answered 400
// "uri is required", so it never reached any business logic — pushed
// the process RSS from 100 MB to 754 MB. Go returns that memory to the
// OS only lazily, so a few concurrent requests from any authenticated
// user are enough to OOM the backend, killing every VM console and the
// UI along with it.
func TestLimitRequestBodyCapsJSONHandlers(t *testing.T) {
	var decoded struct {
		Name string `json:"name"`
	}
	var decodeErr error
	h := limitRequestBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeErr = json.NewDecoder(r.Body).Decode(&decoded)
		w.WriteHeader(http.StatusOK)
	}))

	body := `{"name":"` + strings.Repeat("A", int(defaultMaxBodyBytes)+4096) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(body))
	h.ServeHTTP(httptest.NewRecorder(), req)

	if decodeErr == nil {
		t.Fatalf("an oversized body must fail to decode; handler read %d bytes", len(decoded.Name))
	}
	if !strings.Contains(decodeErr.Error(), "too large") {
		t.Errorf("expected a MaxBytesReader error, got: %v", decodeErr)
	}
}

// TestLimitRequestBodyAllowsNormalPayloads: the cap must be invisible
// to real traffic. A few KB of JSON is the normal shape of every
// mutation in the API.
func TestLimitRequestBodyAllowsNormalPayloads(t *testing.T) {
	var decoded struct {
		Name string `json:"name"`
	}
	var decodeErr error
	h := limitRequestBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeErr = json.NewDecoder(r.Body).Decode(&decoded)
	}))

	body := `{"name":"` + strings.Repeat("A", 8192) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(body))
	h.ServeHTTP(httptest.NewRecorder(), req)

	if decodeErr != nil {
		t.Fatalf("an 8 KB payload must be accepted, got: %v", decodeErr)
	}
	if len(decoded.Name) != 8192 {
		t.Errorf("payload was truncated: got %d bytes", len(decoded.Name))
	}
}

func TestLimitRequestBodyUploadRoutes(t *testing.T) {
	size := defaultMaxBodyBytes + 1
	for _, tc := range []struct {
		method string
		path   string
		upload bool
	}{
		{http.MethodPost, "/api/storage/upload-iso", true},
		{http.MethodPost, "/api/storage/upload-iso/raw?name=test.iso", true},
		{http.MethodPost, "/api/storage/upload-disk", true},
		{http.MethodPost, "/api/media/upload", true},
		{http.MethodPost, "/api/vms/import", true},
		{http.MethodPost, "/api/vms/import-ova", true},
		{http.MethodPost, "/api/vms/abc-123/cover", true},
		{http.MethodPatch, "/api/vms/import", false},
		{http.MethodPatch, "/api/vms/import-ova", false},
		{http.MethodPatch, "/api/vms/import-test", false},
		{http.MethodPost, "/api/vms/import-test/disks", false},
		{http.MethodPost, "/api/vms/%69mport", false},
		{http.MethodPost, "/api/storage/upload-iso/raw/extra", false},
		{http.MethodPost, "/api/media/upload-extra", false},
		{http.MethodDelete, "/api/vms/abc-123/cover", false},
		{http.MethodPost, "/api/vms//cover", false},
		{http.MethodPost, "/api/vms/cover", false},
		{http.MethodPost, "/api/vms/a/b/cover", false},
		{http.MethodPost, "/api/vms/abc-123/cover/x", false},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			var read int64
			var readErr error
			h := limitRequestBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				read, readErr = io.Copy(io.Discard, r.Body)
			}))
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(strings.Repeat("x", int(size))))
			h.ServeHTTP(httptest.NewRecorder(), req)
			if tc.upload {
				if read != size || readErr != nil {
					t.Fatalf("upload read %d of %d bytes: %v", read, size, readErr)
				}
				return
			}
			var tooLarge *http.MaxBytesError
			if read != defaultMaxBodyBytes || !errors.As(readErr, &tooLarge) {
				t.Fatalf("read %d bytes, err = %v; want a body limit error at %d bytes", read, readErr, defaultMaxBodyBytes)
			}
		})
	}
}

func TestIgnoredBodyIsReadBeforeClosing(t *testing.T) {
	for _, tc := range []struct {
		name      string
		size      int
		close     bool
		wantReads bool
	}{
		{"close", 2, true, true},
		{"keep-alive is net/http's job", 2, false, false},
		{"too large to be worth it", int(maxDrainBytes) + 1, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.NewReader(strings.Repeat("x", tc.size))
			req := httptest.NewRequest(http.MethodPost, "/api/vms/x/start", io.NopCloser(body))
			req.ContentLength, req.Close = int64(tc.size), tc.close
			limitRequestBody(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})).ServeHTTP(httptest.NewRecorder(), req)
			if read := body.Len() == 0; read != tc.wantReads {
				t.Errorf("body read = %v, want %v", read, tc.wantReads)
			}
		})
	}
}

// slowServer is the real router behind a server that allows requests a tenth
// of a second. handler answers at path, with the token.
func slowServer(t *testing.T, path string, handler http.HandlerFunc) (srv *httptest.Server, token string) {
	t.Helper()
	authMgr := auth.NewManager("slow-server-test-secret", nil)
	t.Cleanup(authMgr.Close)
	dir := t.TempDir()
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	users, err := user.NewStore(dir)
	if err == nil {
		_, err = users.Create(models.CreateUserRequest{Username: "root", Password: "Str0ng-Pass#2026", Role: models.RoleAdmin})
	}
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(
		&config.Config{DataDir: dir},
		nil, nil, authMgr, nil, nil, nil, users, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	router.Get(path, handler)
	token, _, err = authMgr.GenerateToken("root", models.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	srv = httptest.NewUnstartedServer(router)
	srv.Config.ReadTimeout = 100 * time.Millisecond
	srv.Config.WriteTimeout = 100 * time.Millisecond
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, token
}

func TestDownloadsOutliveTheWriteTimeout(t *testing.T) {
	const path = "/console/slow" // these have one more wrapper than the rest
	for _, tc := range []struct {
		name   string
		lift   bool
		finish bool
	}{{"ordinary answer", false, false}, {"lifted", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			srv, token := slowServer(t, path, func(w http.ResponseWriter, _ *http.Request) {
				if tc.lift {
					withoutWriteTimeout(w)
				}
				(&Handler{}).streamLibvirtWrite(w, nil, func(out io.Writer) error {
					for range 4 {
						if _, err := out.Write([]byte("part")); err != nil {
							return err
						}
						time.Sleep(80 * time.Millisecond)
					}
					return nil
				})
			})
			req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			res, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			got, err := io.ReadAll(res.Body)
			if finished := err == nil && string(got) == "partpartpartpart"; finished != tc.finish {
				t.Errorf("read %q, %v", got, err)
			}
		})
	}
}

// dripReader is an upload that arrives little by little.
type dripReader struct{ left int }

func (d *dripReader) Read(p []byte) (int, error) {
	if d.left == 0 {
		return 0, io.EOF
	}
	d.left--
	time.Sleep(80 * time.Millisecond)
	return copy(p, "part"), nil
}

func TestUploadsOutliveTheServerTimeouts(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		var got int64
		var readErr error
		// Through the middleware alone: the routes of the uploads need a session.
		srv := httptest.NewUnstartedServer(securityHeaders(requestLogger(limitRequestBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got, readErr = io.Copy(io.Discard, r.Body)
			time.Sleep(200 * time.Millisecond) // storing it
			jsonResp(w, http.StatusCreated, map[string]string{"status": "stored"})
		})))))
		srv.Config.ReadTimeout = 100 * time.Millisecond
		srv.Config.WriteTimeout = 100 * time.Millisecond
		srv.EnableHTTP2 = http2
		srv.StartTLS()
		res, err := srv.Client().Post(srv.URL+"/api/vms/import", "application/octet-stream", &dripReader{left: 4})
		if err != nil {
			t.Fatalf("http2 %v: %v", http2, err)
		}
		_ = res.Body.Close()
		if got != 16 || readErr != nil || res.StatusCode != http.StatusCreated {
			t.Errorf("http2 %v: read %d bytes, %v, status %d", http2, got, readErr, res.StatusCode)
		}
		srv.Close()
	}
}

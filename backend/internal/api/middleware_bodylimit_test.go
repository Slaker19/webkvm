package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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

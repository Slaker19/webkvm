package api

import (
	"io"
	"net/http"
	"strings"
	"time"
)

// uploadReadTimeout is how long an actual upload read may take. Bulk upload
// handlers extend the server ReadTimeout while they stream.
const uploadReadTimeout = 2 * time.Minute

// defaultMaxBodyBytes caps the size of an ordinary JSON request body.
//
// 1 MiB is far above anything the API legitimately accepts: the largest
// JSON payloads in the tree are a firewall ruleset import and a
// cloud-init snippet, both of which are bounded well below this.
const defaultMaxBodyBytes int64 = 1 << 20

// exemptFromGlobalLimit matches only POST upload routes whose handlers
// install their own, larger MaxBytesReader.
func exemptFromGlobalLimit(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	// Match the routing path chi uses, including escaped segments.
	path := r.URL.RawPath
	if path == "" {
		path = r.URL.Path
	}
	if isBulkUploadPath(path) {
		return true
	}
	p, ok := strings.CutPrefix(path, "/api/vms/")
	if !ok {
		return false
	}
	id, ok := strings.CutSuffix(p, "/cover")
	return ok && id != "" && !strings.Contains(id, "/")
}

func isBulkUploadPath(path string) bool {
	switch path {
	case "/api/storage/upload-iso", "/api/storage/upload-iso/raw",
		"/api/storage/upload-disk", "/api/media/upload",
		"/api/vms/import", "/api/vms/import-ova":
		return true
	}
	return false
}

// uploadBody extends the read deadline only when the handler actually reads
// the upload; rejected requests keep the server deadline for cleanup.
type uploadBody struct {
	io.ReadCloser
	controller *http.ResponseController
	eof        bool
}

func (b *uploadBody) Read(p []byte) (int, error) {
	if b.eof {
		return 0, io.EOF
	}
	_ = b.controller.SetReadDeadline(time.Now().Add(uploadReadTimeout))
	n, err := b.ReadCloser.Read(p)
	b.eof = err == io.EOF
	return n, err
}

// limitRequestBody caps how many bytes a handler can read from a request.
//
// Handlers across the tree call json.NewDecoder(r.Body).Decode(&req)
// with no bound, and Go's decoder happily allocates whatever it is fed.
// Measured against the live backend: one 200 MB POST to /api/nodes —
// rejected with 400 "uri is required", i.e. a request that never even
// reached any business logic — took the process RSS from 100 MB to
// 754 MB. The memory is only returned to the OS lazily, so a handful of
// concurrent requests from any authenticated user (and, on the
// unauthenticated login route, from anyone at all) is enough to OOM the
// backend and take every VM console and the whole UI down with it.
//
// MaxBytesReader makes the read fail past the limit, so the decoder
// stops early and the handler answers 400 instead of allocating.
func limitRequestBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			next.ServeHTTP(w, r)
			return
		}
		if exemptFromGlobalLimit(r) {
			if r.Method == http.MethodPost && isBulkUploadPath(r.URL.Path) {
				r.Body = &uploadBody{ReadCloser: r.Body, controller: http.NewResponseController(w)}
			}
			next.ServeHTTP(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, defaultMaxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

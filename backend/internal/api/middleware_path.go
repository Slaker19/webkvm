package api

import (
	"net/http"
	"strings"
)

// decodedPath makes the router match on the decoded path. chi prefers RawPath,
// which Go fills in as soon as the client leaves a character such as ( or !
// as it is, and a browser does. A handler then got "Win%20(1).iso" as the name
// of "Win (1).iso". An escaped slash has to stay escaped, or one name would
// become two segments.
func decodedPath(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if raw := strings.ToLower(r.URL.RawPath); raw != "" && !strings.Contains(raw, "%2f") {
			r.URL.RawPath = ""
		}
		next.ServeHTTP(w, r)
	})
}

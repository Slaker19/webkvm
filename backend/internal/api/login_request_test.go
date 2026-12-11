package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"webkvm/internal/config"
)

func TestLoginCompletionRejectsUntrustedRequests(t *testing.T) {
	h := &Handler{}
	handlers := map[string]http.HandlerFunc{
		"/api/auth/login":                 h.Login,
		"/api/auth/login/2fa":             h.Login2FA,
		"/api/auth/webauthn/login/finish": h.WebAuthnLoginFinish,
	}
	for path, handler := range handlers {
		for _, tc := range []struct {
			name  string
			types []string
			want  int
		}{
			{"non-JSON", []string{"text/plain"}, http.StatusUnsupportedMediaType},
			{"missing media type", nil, http.StatusUnsupportedMediaType},
			{"ambiguous media type", []string{"application/json", "text/plain"}, http.StatusUnsupportedMediaType},
			{"cross-origin JSON", []string{"application/json"}, http.StatusForbidden},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "https://kvm.example"+path, strings.NewReader("{}"))
				req.Header.Set("Origin", "https://other.example")
				for _, value := range tc.types {
					req.Header.Add("Content-Type", value)
				}
				rec := httptest.NewRecorder()
				handler(rec, req)
				if rec.Code != tc.want || len(rec.Result().Cookies()) != 0 {
					t.Fatalf("status = %d, want %d with no cookies; response: %s", rec.Code, tc.want, rec.Body)
				}
			})
		}
	}
}

func TestLoginRequestOriginPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, target, origin, fetchSite, cors string
		want                                  bool
	}{
		{name: "CLI", target: "https://kvm.example", want: true},
		{name: "same origin without fetch metadata", target: "https://kvm.example", origin: "https://kvm.example", want: true},
		{name: "same origin behind TLS proxy", target: "http://backend:8080", origin: "https://kvm.example", fetchSite: "same-origin", want: true},
		{name: "explicit CORS origin", target: "https://kvm.example", origin: "https://ui.example", fetchSite: "cross-site", cors: "https://ui.example, https://other.example", want: true},
		{name: "unlisted sibling origin", target: "https://kvm.example", origin: "https://ui.kvm.example", fetchSite: "same-site"},
		{name: "different scheme", target: "https://kvm.example", origin: "http://kvm.example"},
		{name: "opaque origin", target: "https://kvm.example", origin: "null"},
		{name: "cross-site without origin", target: "https://kvm.example", fetchSite: "cross-site"},
		{name: "wildcard CORS", target: "https://kvm.example", origin: "https://ui.example", cors: "*"},
		{name: "wildcard pattern", target: "https://kvm.example", origin: "https://ui.example", cors: "https://*.example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &Handler{cfg: &config.Config{CORSOrigin: tc.cors}}
			req := httptest.NewRequest(http.MethodPost, tc.target+"/api/auth/login", nil)
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			if got := h.requireLoginRequest(httptest.NewRecorder(), req); got != tc.want {
				t.Fatalf("accepted = %v, want %v", got, tc.want)
			}
		})
	}
}

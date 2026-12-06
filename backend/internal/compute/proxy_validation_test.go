package compute

import (
	"errors"
	"strings"
	"testing"

	"webkvm/internal/models"
)

func TestValidateAttachProxyRequest_Valid(t *testing.T) {
	cases := []models.AttachProxyRequest{
		{Listen: "tcp:0.0.0.0:8080", Connect: "tcp:127.0.0.1:80"},
		{Name: "web-8080", Listen: "tcp:0.0.0.0:8080", Connect: "tcp:127.0.0.1:80", NAT: true},
		{Listen: "udp:0.0.0.0:5353", Connect: "udp:10.0.0.2:53", NAT: true},
		{Listen: "tcp:[::]:8443", Connect: "tcp:[::1]:443", NAT: true},
		{Listen: "tcp:0.0.0.0:8000-8010", Connect: "tcp:127.0.0.1:8000-8010"},
		{Listen: "tcp:0.0.0.0:80,443", Connect: "tcp:127.0.0.1:8080,8443"},
		{Listen: "unix:/tmp/host.sock", Connect: "unix:/run/app.sock"},
		{Listen: "tcp:127.0.0.1:8080", Connect: "unix:/run/app.sock"},
		{Listen: "tcp:0.0.0.0:8080", Connect: "udp:127.0.0.1:8080", NAT: false},
	}
	for _, tc := range cases {
		req := tc
		if err := ValidateAttachProxyRequest(&req); err != nil {
			t.Errorf("ValidateAttachProxyRequest(%+v) unexpected error: %v", tc, err)
		}
	}
}

func TestValidateAttachProxyRequest_RejectsInvalid(t *testing.T) {
	cases := []struct {
		name    string
		req     models.AttachProxyRequest
		wantSub string
	}{
		{
			name:    "missing listen",
			req:     models.AttachProxyRequest{Connect: "tcp:127.0.0.1:80"},
			wantSub: "listen address is required",
		},
		{
			name:    "missing connect",
			req:     models.AttachProxyRequest{Listen: "tcp:0.0.0.0:8080"},
			wantSub: "connect address is required",
		},
		{
			name:    "unknown listen protocol",
			req:     models.AttachProxyRequest{Listen: "http:0.0.0.0:8080", Connect: "tcp:127.0.0.1:80"},
			wantSub: "unknown listen protocol",
		},
		{
			name:    "unknown connect protocol",
			req:     models.AttachProxyRequest{Listen: "tcp:0.0.0.0:8080", Connect: "sctp:127.0.0.1:80"},
			wantSub: "unknown connect protocol",
		},
		{
			name:    "port zero",
			req:     models.AttachProxyRequest{Listen: "tcp:0.0.0.0:0", Connect: "tcp:127.0.0.1:80"},
			wantSub: "out of range",
		},
		{
			name:    "port above 65535",
			req:     models.AttachProxyRequest{Listen: "tcp:0.0.0.0:8080", Connect: "tcp:127.0.0.1:65536"},
			wantSub: "out of range",
		},
		{
			name:    "non-numeric port",
			req:     models.AttachProxyRequest{Listen: "tcp:0.0.0.0:http", Connect: "tcp:127.0.0.1:80"},
			wantSub: "must be numeric",
		},
		{
			name:    "inverted port range",
			req:     models.AttachProxyRequest{Listen: "tcp:0.0.0.0:9000-8000", Connect: "tcp:127.0.0.1:80"},
			wantSub: "end port must be greater",
		},
		{
			name:    "range upper bound out of range",
			req:     models.AttachProxyRequest{Listen: "tcp:0.0.0.0:65530-65536", Connect: "tcp:127.0.0.1:80"},
			wantSub: "out of range",
		},
		{
			name:    "invalid IP address",
			req:     models.AttachProxyRequest{Listen: "tcp:example.com:8080", Connect: "tcp:127.0.0.1:80"},
			wantSub: "invalid listen IP",
		},
		{
			name:    "nat with unix socket",
			req:     models.AttachProxyRequest{Listen: "unix:/tmp/a.sock", Connect: "unix:/tmp/b.sock", NAT: true},
			wantSub: "nat=true",
		},
		{
			name:    "nat with mismatched protocols",
			req:     models.AttachProxyRequest{Listen: "tcp:0.0.0.0:8080", Connect: "udp:127.0.0.1:80", NAT: true},
			wantSub: "nat=true",
		},
		{
			name:    "nat with mixed IP versions",
			req:     models.AttachProxyRequest{Listen: "tcp:0.0.0.0:8080", Connect: "tcp:[::1]:80", NAT: true},
			wantSub: "cannot mix IPv4 and IPv6",
		},
		{
			name:    "more connect ports than listen ports",
			req:     models.AttachProxyRequest{Listen: "tcp:0.0.0.0:8080", Connect: "tcp:127.0.0.1:80,81"},
			wantSub: "mismatch between listen port(s) and connect port(s)",
		},
		{
			name:    "invalid device name",
			req:     models.AttachProxyRequest{Name: "../evil", Listen: "tcp:0.0.0.0:8080", Connect: "tcp:127.0.0.1:80"},
			wantSub: "invalid proxy device name",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			err := ValidateAttachProxyRequest(&req)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !errors.Is(err, ErrInvalidInput) {
				t.Errorf("error %v does not wrap ErrInvalidInput", err)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantSub)) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}

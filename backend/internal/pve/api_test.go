package pve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A Proxmox node ships a self-signed certificate. The client must not fall
// back to "accept anything": it has to accept exactly the certificate seen
// when the node was provisioned.
func TestTrustCertPinsTheCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
	}))
	defer srv.Close()

	host, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(srv.Certificate().Raw)
	pin := hex.EncodeToString(sum[:])

	// 1. The pin the node actually presents is accepted.
	got, err := TLSCertFingerprint(context.Background(), host, atoi(t, port))
	if err != nil {
		t.Fatal(err)
	}
	if got != pin {
		t.Fatalf("captured fingerprint %s, want %s", got, pin)
	}
	api, err := NewAPIClient(host, atoi(t, port), "u@pve!t", "s", false)
	if err != nil {
		t.Fatal(err)
	}
	api.TrustCert(got)
	if _, err := api.ListGuests(context.Background()); err != nil {
		t.Fatalf("pinned certificate rejected: %v", err)
	}

	// 2. Any other certificate is refused with an actionable message.
	other := strings.Repeat("ab", 32)
	api2, err := NewAPIClient(host, atoi(t, port), "u@pve!t", "s", false)
	if err != nil {
		t.Fatal(err)
	}
	api2.TrustCert(other)
	_, err = api2.ListGuests(context.Background())
	if err == nil {
		t.Fatal("a different certificate was accepted")
	}
	if !strings.Contains(err.Error(), "changed since it was connected") {
		t.Errorf("unhelpful error: %v", err)
	}

	// 3. Without a pin and without insecure, the self-signed chain is refused
	//    (the bug this test exists for).
	api3, _ := NewAPIClient(host, atoi(t, port), "u@pve!t", "s", false)
	if _, err := api3.ListGuests(context.Background()); err == nil {
		t.Fatal("self-signed certificate accepted without a pin")
	}
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			t.Fatalf("bad port %q", s)
		}
		n = n*10 + int(r-'0')
	}
	return n
}

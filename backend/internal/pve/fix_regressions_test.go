package pve

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// Two writes at once used to share one ".tmp" file and a read-modify-write
// with no lock, so a burst of sources could end up as an empty list on disk.
func TestSourcesConcurrentPutKeepsEverySource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pve-sources.json")
	src := &Sources{Path: path}

	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- src.Put(Connection{
				Host: fmt.Sprintf("pve-%d", i), Port: 8006, TokenSecret: "secret",
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Put: %v", err)
		}
	}
	all, err := src.LoadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 12 {
		t.Fatalf("saved %d sources, want 12", len(all))
	}
}

func TestImportRejectsAnInjectedMode(t *testing.T) {
	_, err := Import(context.Background(), Options{VMID: 100, Mode: "snapshot --bwlimit 1"})
	if err == nil || !strings.Contains(err.Error(), "unsupported mode") {
		t.Fatalf("want an unsupported mode error, got %v", err)
	}
}

// A non-default SSH port has to be bracketed in known_hosts or the key is
// filed under the bare host and every handshake fails as unknown.
func TestKnownHostsLineUsesThePort(t *testing.T) {
	key := mustTestKey(t)
	if got := knownHostsLine("10.0.0.5", 22, key); !strings.HasPrefix(got, "10.0.0.5 ") {
		t.Fatalf("port 22: %q", got)
	}
	if got := knownHostsLine("10.0.0.5", 2222, key); !strings.HasPrefix(got, "[10.0.0.5]:2222 ") {
		t.Fatalf("custom port: %q", got)
	}
}

func mustTestKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

func TestPinKnownHostsRejectsAMalformedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	if err := pinKnownHosts(path, "   "); err == nil {
		t.Fatal("a line with no key must be rejected, not panic")
	}
}

// An IPv6 literal has to be bracketed or the port parses as part of the host.
func TestAPIClientBaseURLBracketsIPv6(t *testing.T) {
	c := &APIClient{Host: "2001:db8::1", Port: 8006}
	if got := c.baseURL(); got != "https://[2001:db8::1]:8006/api2/json" {
		t.Fatalf("baseURL = %q", got)
	}
}

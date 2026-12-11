package ha

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"webkvm/internal/netguard"
)

func TestProtectClusterJail(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nft"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	path := filepath.Join(dir, "corosync.conf")
	conf := "nodelist {\n node {\n name: one\n ring0_addr: 192.0.2.1\n }\n node {\n name: two\n ring0_addr: 192.0.2.2\n }\n node {\n name: three\n ring0_addr: 2001:db8::1\n }\n}\n"
	if err := os.WriteFile(path, []byte(conf), 0600); err != nil {
		t.Fatal(err)
	}
	j, err := netguard.New(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.ManualBan("192.0.2.1", "test", "ssh", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := j.ManualBan("2001:db8::1", "test", "ssh", time.Hour); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := ProtectClusterJail(context.Background(), path, j); err != nil {
			t.Fatal(err)
		}
	}
	if j.IsBanned("192.0.2.1") || j.IsBanned("2001:db8::1") || !j.IsAllowedPublic("192.0.2.1") || !j.IsAllowedPublic("192.0.2.2") || !j.IsAllowedPublic("2001:db8::1") || j.IsAllowedPublic("192.0.2.3") {
		t.Fatal("cluster members must be unbanned and allowed, but not outsiders")
	}
	if got := len(j.GetWhitelist()); got != 5 {
		t.Fatalf("whitelist contains %d entries, want 5", got)
	}
	reloaded, err := netguard.New(dir, nil)
	if err != nil || !reloaded.IsAllowedPublic("192.0.2.1") || reloaded.IsBanned("192.0.2.1") {
		t.Fatalf("whitelist or unban did not persist: %v", err)
	}
}

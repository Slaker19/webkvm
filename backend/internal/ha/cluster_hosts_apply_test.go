package ha

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func hostsFixEnv(t *testing.T, cloudDir bool, addrs []netip.Addr) (ClusterEnv, string, string) {
	t.Helper()
	root := t.TempDir()
	hosts := filepath.Join(root, "hosts")
	initial := "127.0.0.1 localhost\n127.0.1.1 node-a node-a\n::1 localhost\n"
	if err := os.WriteFile(hosts, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	cdir := ""
	if cloudDir {
		cdir = filepath.Join(root, "cloud.cfg.d")
		if err := os.MkdirAll(cdir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := ClusterEnv{
		HostsPath:    hosts,
		CloudInitDir: cdir,
		Hostname:     func() (string, error) { return "node-a", nil },
		LocalIPs:     func() []netip.Addr { return addrs },
	}
	return env, root, initial
}

func TestApplyHostsFixWithCloudInitThenRevert(t *testing.T) {
	env, root, initial := hostsFixEnv(t, true, []netip.Addr{netip.MustParseAddr("192.0.2.254")})
	backupRoot := filepath.Join(root, "backups")
	res, err := env.ApplyHostsFix(backupRoot)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !res.HostsChanged || !res.DropInWritten || res.RealAddr != "192.0.2.254" {
		t.Fatalf("unexpected result: %+v", res)
	}
	hostsNow, _ := os.ReadFile(env.HostsPath)
	if strings.Contains(string(hostsNow), "127.0.1.1 node-a") || !strings.Contains(string(hostsNow), "192.0.2.254 node-a") {
		t.Fatalf("hosts not corrected:\n%s", hostsNow)
	}
	dropIn, err := os.ReadFile(filepath.Join(env.CloudInitDir, CloudInitHostsDropInName))
	if err != nil || string(dropIn) != CloudInitHostsDropIn() {
		t.Fatalf("drop-in not written as expected: %v", err)
	}

	if err := env.RevertHostsFix(backupRoot, res.BackupDir); err != nil {
		t.Fatalf("revert: %v", err)
	}
	back, _ := os.ReadFile(env.HostsPath)
	if string(back) != initial {
		t.Fatalf("revert must restore the exact original hosts:\n%s", back)
	}
	if _, err := os.Stat(filepath.Join(env.CloudInitDir, CloudInitHostsDropInName)); !os.IsNotExist(err) {
		t.Fatal("revert must remove a drop-in that did not exist before")
	}
}

func TestApplyHostsFixWithoutCloudInit(t *testing.T) {
	env, root, initial := hostsFixEnv(t, false, []netip.Addr{netip.MustParseAddr("192.0.2.254")})
	backupRoot := filepath.Join(root, "backups")
	res, err := env.ApplyHostsFix(backupRoot)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !res.HostsChanged || res.DropInWritten || res.DropInSkipped == "" {
		t.Fatalf("without cloud-init only hosts must change: %+v", res)
	}
	if err := env.RevertHostsFix(backupRoot, res.BackupDir); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if back, _ := os.ReadFile(env.HostsPath); string(back) != initial {
		t.Fatal("revert must restore the original hosts")
	}
}

func TestRevertRestoresPreviousDropIn(t *testing.T) {
	env, root, _ := hostsFixEnv(t, true, []netip.Addr{netip.MustParseAddr("192.0.2.254")})
	prev := []byte("# admin's own drop-in\n")
	dropIn := filepath.Join(env.CloudInitDir, CloudInitHostsDropInName)
	if err := os.WriteFile(dropIn, prev, 0o644); err != nil {
		t.Fatal(err)
	}
	backupRoot := filepath.Join(root, "backups")
	res, err := env.ApplyHostsFix(backupRoot)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if err := env.RevertHostsFix(backupRoot, res.BackupDir); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if got, _ := os.ReadFile(dropIn); !bytes.Equal(got, prev) {
		t.Fatalf("revert must restore the previous drop-in, got %q", got)
	}
}

func TestApplyHostsFixWithoutRoutableAddressTouchesNothing(t *testing.T) {
	env, root, initial := hostsFixEnv(t, true, []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("fe80::1")})
	if _, err := env.ApplyHostsFix(filepath.Join(root, "backups")); err == nil {
		t.Fatal("no routable address must be an error")
	}
	if back, _ := os.ReadFile(env.HostsPath); string(back) != initial {
		t.Fatal("hosts must not change when apply fails")
	}
	if _, err := os.Stat(filepath.Join(env.CloudInitDir, CloudInitHostsDropInName)); !os.IsNotExist(err) {
		t.Fatal("drop-in must not be written when apply fails")
	}
}

// The revert endpoint takes a directory from the request; anything outside the
// node's own backup root must be refused before a single file is opened.
func TestRevertHostsFixRejectsDirectoryOutsideRoot(t *testing.T) {
	env, root, _ := hostsFixEnv(t, false, []netip.Addr{netip.MustParseAddr("192.0.2.254")})
	backupRoot := filepath.Join(root, "backups")
	if err := os.MkdirAll(backupRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	for _, dir := range []string{outside, filepath.Join(backupRoot, "..", "..", "etc"), "."} {
		if err := env.RevertHostsFix(backupRoot, dir); err == nil {
			t.Fatalf("dir %q must be rejected", dir)
		}
	}
	t.Run("symlink", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(outside, hostsFixBackupFile), []byte("backup fixture\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(backupRoot, "escape")
		if err := os.Symlink(outside, link); err != nil {
			if errors.Is(err, os.ErrPermission) || runtime.GOOS == "windows" {
				t.Skipf("cannot create symlink: %v", err)
			}
			t.Fatal(err)
		}
		want := fmt.Sprintf("backup directory %q is not inside %q", link, backupRoot)
		if err := env.RevertHostsFix(backupRoot, link); err == nil || err.Error() != want {
			t.Fatalf("revert via symlink: got %v, want %s", err, want)
		}
	})
}

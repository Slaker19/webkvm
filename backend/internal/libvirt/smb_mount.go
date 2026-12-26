package libvirt

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"webkvm/internal/sysutil"
)

// WebKVM's own SMB/CIFS mounting for AUTHENTICATED shares.
//
// libvirt's netfs storage-pool driver has no supported way to carry
// CIFS credentials: its <source><auth type='...'> element only accepts
// "chap" (iscsi) and "ceph" (rbd) — confirmed against the installed
// libvirt's own storagepool.rng schema (`sourcenetfs` never references
// `sourceinfoauth` at all). Defining a pool with a hand-rolled
// <auth type='cifs'> block is silently accepted by StoragePoolDefineXML
// but then IGNORED when libvirt actually mounts the share, which falls
// back to an anonymous/guest mount — a real, live-confirmed failure
// ("mount error(13): Permission denied") against any share that
// requires a login, not just a theoretical gap.
//
// So for a CIFS pool WITH credentials, WebKVM mounts the share itself
// via a systemd .mount unit (survives reboots, unlike a bare `mount`
// call) plus a root-only credentials file, then defines a plain "dir"
// libvirt pool on top of the already-mounted path — libvirt never sees
// the password at all. A CIFS pool with NO credentials (anonymous/guest
// share) still goes through libvirt's native netfs+cifs pool untouched,
// which works fine since there's no auth to carry.
var smbCredentialsDir = "/etc/webkvm"

var unitDir = "/etc/systemd/system"

// smbCreateMu lets one pool with its own SMB mount be created at a time.
var smbCreateMu sync.Mutex

// smbCredentialsPath builds the root-only credentials file path for a
// self-managed SMB pool mount. poolName is validated by validPoolName in
// CreateStoragePool (storage.go) before this is ever reached — it cannot
// contain '/', '.', or '..'.
func smbCredentialsPath(poolName string) string {
	if poolName == "" || strings.Contains(poolName, "/") || strings.Contains(poolName, "\\") || strings.Contains(poolName, "..") {
		return ""
	}
	return filepath.Join(smbCredentialsDir, "smb-creds-"+poolName) // lgtm[go/path-injection] - poolName validated, see func comment
}

// smbMountUnitName asks systemd itself for the exact unit name a mount
// at this path must use — a .mount unit's name is required to be the
// escaped form of its own target path, and hand-rolling systemd's
// escaping rules is more fragile than just asking the real binary.
func smbMountUnitName(mountpoint string) (string, error) {
	if name, ok := smbUnitNames.Load(mountpoint); ok {
		return name.(string), nil
	}
	out, err := sysutil.DefaultRunner.RunWithTimeout("systemd-escape", 10*time.Second, "--path", "--suffix=mount", mountpoint)
	if err != nil {
		return "", fmt.Errorf("systemd-escape: %w", err)
	}
	name := strings.TrimSpace(string(out))
	smbUnitNames.Store(mountpoint, name)
	return name, nil
}

// smbUnitNames keeps the answers of systemd-escape, which only depend on the path.
var smbUnitNames sync.Map

// ownSMBUnit returns our unit that mounts an SMB share at path, if there is one.
func ownSMBUnit(path string) (name string, ok bool) {
	name, err := smbMountUnitName(path)
	if err != nil {
		return "", false
	}
	unit, err := os.ReadFile(filepath.Join(unitDir, name)) // lgtm[go/path-injection] - systemd-escape's own output
	return name, err == nil && isSMBUnit(string(unit))
}

func validateNoControlChars(values ...string) error {
	for _, v := range values {
		if strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("value contains invalid control characters or newlines")
		}
	}
	return nil
}

// mountSMBShare mounts an authenticated CIFS share at mountpoint via a
// systemd .mount unit and a root-only credentials file. Rolls back
// (removes the credentials file / unit file it already wrote) on any
// failure so a failed attempt never leaves an orphan behind. poolName
// is validated by validPoolName and mountpoint by validatePoolPath,
// both in the request path before CreateStoragePool ever calls this.
func mountSMBShare(poolName, host, shareDir, mountpoint, user, pass string) error {
	if strings.Contains(mountpoint, "..") {
		return fmt.Errorf("invalid mountpoint: traversal not allowed")
	}
	if strings.Contains(poolName, "/") || strings.Contains(poolName, "\\") || strings.Contains(poolName, "..") {
		return fmt.Errorf("invalid pool name: traversal not allowed")
	}
	if err := validateNoControlChars(poolName, host, shareDir, mountpoint, user, pass); err != nil {
		return err
	}
	if err := os.MkdirAll(mountpoint, 0755); err != nil { // lgtm[go/path-injection] - mountpoint validated, see func comment
		return fmt.Errorf("create mountpoint: %w", err)
	}
	if err := os.MkdirAll(smbCredentialsDir, 0755); err != nil {
		return fmt.Errorf("create credentials dir: %w", err)
	}
	credPath := smbCredentialsPath(poolName)
	if err := os.WriteFile(credPath, []byte(smbLogin(user, pass)), 0600); err != nil { // lgtm[go/path-injection] - credPath validated, see smbCredentialsPath's comment
		return fmt.Errorf("write credentials: %w", err)
	}

	unitName, err := smbMountUnitName(mountpoint)
	if err != nil {
		os.Remove(credPath)
		return err
	}
	unitPath := filepath.Join(unitDir, unitName) // lgtm[go/path-injection] - unitName is systemd-escape's own output, see smbMountUnitName's comment
	share := strings.TrimPrefix(shareDir, "/")
	unitContent := fmt.Sprintf(`[Unit]
Description=WebKVM SMB mount for pool %s

[Mount]
What=//%s/%s
Where=%s
Type=cifs
Options=credentials=%s,uid=0,gid=0,file_mode=0777,dir_mode=0777,vers=3.0

[Install]
WantedBy=multi-user.target
`, poolName, host, share, mountpoint, credPath)

	if err := os.WriteFile(unitPath, []byte(unitContent), 0644); err != nil {
		os.Remove(credPath)
		return fmt.Errorf("write mount unit: %w", err)
	}

	if out, err := systemctl("daemon-reload"); err != nil {
		os.Remove(unitPath)
		os.Remove(credPath)
		return fmt.Errorf("daemon-reload: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := systemctl("enable", "--now", unitName); err != nil {
		_, _ = systemctl("disable", unitName)
		os.Remove(unitPath)
		os.Remove(credPath)
		_, _ = systemctl("daemon-reload")
		return fmt.Errorf("mount failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// changeSMBLogin mounts the share of a pool again with another user and password,
// or as it was if those do not work.
func changeSMBLogin(ctx context.Context, ref poolRef, user, pass string) error {
	if err := validateNoControlChars(user, pass); err != nil {
		return err
	}
	unit, host, err := smbMount(ref)
	if err != nil {
		return err
	}
	if err := serverAnswers(ctx, "cifs", host, ""); err != nil {
		return err
	}
	login := smbCredentialsPath(ref.name)
	old, err := os.ReadFile(login) // lgtm[go/path-injection] - see smbCredentialsPath's comment
	if err != nil {
		return err
	}
	mount := func(content []byte) error {
		if err := hostMounts.Detach(filepath.Clean(ref.path)); err != nil {
			return err
		}
		if err := os.WriteFile(login, content, 0600); err != nil { // lgtm[go/path-injection] - see smbCredentialsPath's comment
			return err
		}
		if out, err := systemctl("start", unit); err != nil {
			return fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if err := mount([]byte(smbLogin(user, pass))); err != nil {
		if back := mount(old); back != nil {
			slog.Warn("smb_remount_failed", "pool", ref.name, "err", back)
		}
		return fmt.Errorf("%w: %w", ErrShareLogin, err)
	}
	return nil
}

func smbLogin(user, pass string) string {
	return fmt.Sprintf("username=%s\npassword=%s\n", user, pass)
}

// systemctl waits for systemd, which gives a mount a minute and a half.
func systemctl(args ...string) ([]byte, error) {
	return sysutil.DefaultRunner.RunWithTimeout("systemctl", 2*time.Minute, args...)
}

// unmountSMBShare tears down a self-managed SMB mount, if one exists
// at mountpoint (identified by the deterministic unit name derived
// from the path — no separate state file needed, mirroring the
// per-bridge dnsmasq unit pattern elsewhere in this package). A
// mountpoint with no matching unit is silently a no-op.
func unmountSMBShare(poolName, mountpoint string) error {
	unitName, err := smbMountUnitName(mountpoint)
	if err != nil {
		return err
	}
	unitPath := filepath.Join(unitDir, unitName) // lgtm[go/path-injection] - unitName is systemd-escape's own output, see smbMountUnitName's comment
	if _, err := os.Stat(unitPath); os.IsNotExist(err) {
		return nil // not one of ours
	}
	// Remove the .automount trigger too. An orphaned automount stays
	// enabled, re-arms at every boot and overlays an autofs on the
	// mountpoint, hiding whatever the directory really contains while
	// every access fails with "unit to trigger not loaded".
	automountName := strings.TrimSuffix(unitName, ".mount") + ".automount"
	_, _ = systemctl("disable", "--now", automountName)
	if err := hostMounts.Detach(filepath.Clean(mountpoint)); err != nil {
		return err
	}
	_, _ = systemctl("disable", "--now", unitName)
	os.Remove(filepath.Join(unitDir, automountName)) // lgtm[go/path-injection] - derived from systemd-escape output
	os.Remove(unitPath)
	if credPath := smbCredentialsPath(poolName); credPath != "" {
		os.Remove(credPath)
	}
	_, _ = systemctl("daemon-reload")
	return nil
}

// isSelfManagedSMBMount reports whether mountpoint is an SMB share mounted by
// our own systemd unit, which DeletePool tears down with the pool. The disks
// that WebKVM mounts have units with the same names, and those stay.
// An orphaned .automount with no .mount counts too, so DeletePool can
// clear that broken state instead of leaving an armed trigger behind.
func isSelfManagedSMBMount(mountpoint string) bool {
	unitName, err := smbMountUnitName(mountpoint)
	if err != nil {
		return false
	}
	if unit, err := os.ReadFile(filepath.Join(unitDir, unitName)); err == nil { // lgtm[go/path-injection] - unitName is systemd-escape's own output, see smbMountUnitName's comment
		return isSMBUnit(string(unit))
	}
	automountName := strings.TrimSuffix(unitName, ".mount") + ".automount"
	_, err = os.Stat(filepath.Join(unitDir, automountName)) // lgtm[go/path-injection] - derived from systemd-escape output
	return err == nil
}

// hasMountUnit reports whether /etc has a unit that mounts something at path.
func hasMountUnit(path string) bool {
	unitName, err := smbMountUnitName(path)
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(unitDir, unitName))
	return err == nil
}

func isSMBUnit(unit string) bool { return strings.Contains(unit, "\nType=cifs\n") }

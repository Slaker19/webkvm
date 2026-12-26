package backupstore

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"webkvm/internal/diskstate"
	"webkvm/internal/sysutil"

	"golang.org/x/sys/unix"
)

func openNetworkBackupDir(tgt Target, dataDir string) (backupOutputDir, error) {
	cleaned := filepath.Clean(tgt.Path)
	if !filepath.IsAbs(cleaned) {
		return backupOutputDir{}, ValidateTargetPath(tgt.Path, dataDir)
	}
	resolved := resolveForCheck(cleaned)
	if err := validateResolvedTargetPath(cleaned, resolved, dataDir); err != nil {
		return backupOutputDir{}, err
	}
	mountError := func(detail any) error {
		return fmt.Errorf("%w: mount %s at %q before running the backup: %v",
			ErrTargetPathUnwritable, tgt.Type, tgt.Path, detail)
	}
	fd, err := unix.Open(resolved, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return backupOutputDir{}, mountError(err)
	}
	dir := backupOutputDir{os.NewFile(uintptr(fd), resolved)}
	var stat unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &stat); err != nil {
		_ = dir.Close()
		return backupOutputDir{}, mountError(err)
	}
	if stat.Mask&unix.STATX_MNT_ID == 0 {
		_ = dir.Close()
		return backupOutputDir{}, mountError("kernel did not report the mount ID")
	}
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		_ = dir.Close()
		return backupOutputDir{}, mountError(err)
	}
	if !matchesNetworkMount(info, stat.Mnt_id, resolved, tgt.Type) {
		_ = dir.Close()
		return backupOutputDir{}, mountError("path is not an active mount point of the expected filesystem type")
	}
	return dir, nil
}

func matchesNetworkMount(info []byte, mountID uint64, mountpoint string, kind TargetType) bool {
	id := strconv.FormatUint(mountID, 10)
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range bytes.SplitSeq(info, []byte{'\n'}) {
		left, right, ok := strings.Cut(string(line), " - ")
		fields, fs := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 6 || len(fs) < 3 || fields[0] != id || unescape.Replace(fields[4]) != mountpoint {
			continue
		}
		switch kind {
		case TargetNFS:
			return fs[0] == "nfs" || fs[0] == "nfs4"
		case TargetSMB:
			return fs[0] == "cifs" || fs[0] == "smb" || fs[0] == "smb3" || fs[0] == "smbfs"
		}
	}
	return false
}

// WebKVM's own NFS/SMB mounting for backup targets — mirrors
// internal/libvirt/smb_mount.go's approach (used for storage pools) for
// the same reasons, but independent of libvirt: a backup target's local
// path is not a libvirt storage pool, so there's no netfs pool driver to
// delegate to here at all. Every nfs/smb target with a Host set is
// mounted by WebKVM itself via a systemd .mount unit (survives reboots)
// and, for SMB with credentials, a root-only credentials file — the
// password never appears in a command line, a config file readable by
// non-root, or anywhere in targets.json.
const backupCredentialsDir = "/etc/webkvm"

// The tests replace these.
var (
	unitDir      = "/etc/systemd/system"
	shareTestDir = "/run/webkvm"
)

// backupCredentialsPath builds the root-only credentials file path for a
// self-managed SMB backup target. targetID is always newID()-generated
// by Store.CreateTarget, never user-supplied text.
func backupCredentialsPath(targetID string) string {
	if targetID == "" || strings.Contains(targetID, "/") || strings.Contains(targetID, "\\") || strings.Contains(targetID, "..") {
		return ""
	}
	return filepath.Join(backupCredentialsDir, "backup-smb-creds-"+targetID) // lgtm[go/path-injection] - targetID always internally generated, see func comment
}

// mountUnitName asks systemd itself for the exact unit name a mount at
// this path must use — a .mount unit's name is required to be the
// escaped form of its own target path.
func mountUnitName(mountpoint string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := sysutil.Stdout(ctx, "systemd-escape", "--path", "--suffix=mount", mountpoint)
	if err != nil {
		return "", fmt.Errorf("systemd-escape: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func writeMountUnit(unitName, unitContent string) error {
	unitPath := filepath.Join(unitDir, unitName)
	if err := os.WriteFile(unitPath, []byte(unitContent), 0644); err != nil {
		return fmt.Errorf("write mount unit: %w", err)
	}
	systemctl := func(args ...string) ([]byte, error) {
		return sysutil.DefaultRunner.RunWithTimeout("systemctl", 2*time.Minute, args...)
	}
	if out, err := systemctl("daemon-reload"); err != nil {
		os.Remove(unitPath)
		return fmt.Errorf("daemon-reload: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := systemctl("enable", "--now", unitName); err != nil {
		// systemctl only reports "Job failed". The reason (bad credentials,
		// unreachable host, unsupported SMB version) is in the unit's journal.
		detail := mountFailureDetail(unitName)
		_, _ = systemctl("disable", unitName)
		os.Remove(unitPath)
		_, _ = systemctl("daemon-reload")
		msg := fmt.Sprintf("mount failed: %v (%s)", err, strings.TrimSpace(string(out)))
		if detail != "" {
			msg += ": " + detail
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

// mountErrorLine matches the lines mount.cifs and mount.nfs write when a
// mount is refused. Systemd bookkeeping lines are excluded on purpose.
var mountErrorLine = regexp.MustCompile(`(?i)mount error|permission denied|no route to host|connection refused|connection timed out|name or service not known|no such file|invalid argument|protocol|unable to|could not`)

// mountFailureDetail returns the mount.cifs/mount.nfs error lines from the
// unit's journal, joined on one line, or "" if the journal has none.
func mountFailureDetail(unitName string) string {
	out, err := sysutil.DefaultRunner.RunWithTimeout("journalctl", 10*time.Second, "-u", unitName, "--no-pager", "-o", "cat", "-n", "50")
	if err != nil {
		return ""
	}
	return filterMountErrors(string(out))
}

func filterMountErrors(journal string) string {
	var keep []string
	for _, line := range strings.Split(journal, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && mountErrorLine.MatchString(line) {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "; ")
}

func validateNoControlChars(values ...string) error {
	for _, v := range values {
		if strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("value contains invalid control characters or newlines")
		}
	}
	return nil
}

// mountNFSTarget mounts an NFS export at mountpoint via a systemd
// .mount unit. NFS has no per-connection credentials to carry (access
// control is the remote server's own doing — its exports file plus
// Unix permissions), so there's no secrets file here. mountpoint is
// always validated by ValidateTargetPath in the only caller
// (Store.CreateTarget), before this function ever runs.
func mountNFSTarget(host, remoteDir, mountpoint string) error {
	if strings.Contains(mountpoint, "..") {
		return fmt.Errorf("invalid mountpoint: traversal not allowed")
	}
	if err := validateNoControlChars(host, remoteDir, mountpoint); err != nil {
		return err
	}
	if err := os.MkdirAll(mountpoint, 0755); err != nil { // lgtm[go/path-injection] - mountpoint validated, see func comment
		return fmt.Errorf("create mountpoint: %w", err)
	}
	unitName, err := mountUnitName(mountpoint)
	if err != nil {
		return err
	}
	return writeMountUnit(unitName, nfsUnit(host, remoteDir, mountpoint))
}

// nfsUnit mounts with "soft": when the server stops answering, reads and
// writes fail after some minutes, as they do with SMB, instead of waiting for it
// for good. Every write of a backup is checked, so none is lost in silence. With
// "nofail" the VMs do not wait for the server of the copies when the host starts.
func nfsUnit(host, remoteDir, mountpoint string) string {
	return fmt.Sprintf(`[Unit]
Description=WebKVM NFS backup target mount

[Mount]
What=%s:%s
Where=%s
Type=nfs
Options=soft,nofail

[Install]
WantedBy=multi-user.target
`, host, remoteDir, mountpoint)
}

// updateShareUnits gives the units of earlier versions the options of today, which count from the next time that the share is mounted.
func (s *Store) updateShareUnits() {
	s.mountMu.Lock()
	defer s.mountMu.Unlock()
	changed := false
	for _, t := range s.ListTargets() {
		if !t.isShare() {
			continue
		}
		unit, found := mountUnitFile(t.Path)
		if !found || !strings.Contains(unit, "\nDescription=WebKVM ") || strings.Contains(unit, "nofail") {
			continue
		}
		head, options, ok := strings.Cut(unit, "\nOptions=")
		switch {
		case ok:
			unit = head + "\nOptions=nofail," + options
		case t.Type == TargetNFS:
			unit = nfsUnit(t.Host, t.SourceDir, t.Path)
		default:
			continue
		}
		name, err := mountUnitName(t.Path)
		if err == nil {
			err = os.WriteFile(filepath.Join(unitDir, name), []byte(unit), 0o644)
		}
		if err != nil {
			slog.Warn("backup_share_unit", "target", t.ID, "err", err)
			continue
		}
		changed = true
	}
	if changed {
		_, _ = sysutil.DefaultRunner.RunWithTimeout("systemctl", time.Minute, "daemon-reload")
	}
}

// shareServerAnswers returns an error if the server of a share does not take
// connections: mount would try for minutes and then not say why.
func shareServerAnswers(t Target) error {
	ports := []string{"2049"}
	if t.Type == TargetSMB {
		ports = []string{"445", "139"}
	}
	var err error
	for _, port := range ports {
		var conn net.Conn
		conn, err = net.DialTimeout("tcp", net.JoinHostPort(strings.Trim(t.Host, "[]"), port), 5*time.Second)
		if err == nil {
			return conn.Close()
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			break // it is off
		}
	}
	return fmt.Errorf("%w: the server does not answer: %w", ErrShareDown, err)
}

// TestShare mounts a share apart from where the target has it, for a moment,
// and writes to it.
func TestShare(t Target) (string, error) {
	if err := validateNoControlChars(t.Host, t.SourceDir, t.Username, t.Secret.Password); err != nil {
		return "", err
	}
	if err := shareServerAnswers(t); err != nil {
		return "", err
	}
	if err := os.MkdirAll(shareTestDir, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(shareTestDir, "test-share-")
	if err != nil {
		return "", err
	}
	defer os.Remove(dir)
	kind, source, options := "nfs", t.Host+":"+t.SourceDir, "soft,timeo=50,retrans=1"
	if t.Type == TargetSMB {
		credentials := ""
		if t.Username != "" {
			credentials = dir + ".cred"
			defer os.Remove(credentials)
			if err := os.WriteFile(credentials, smbCredentials(t.Username, t.Secret.Password), 0o600); err != nil {
				return "", err
			}
		}
		kind, source, options = "cifs", "//"+t.Host+"/"+strings.TrimPrefix(t.SourceDir, "/"), smbOptions(credentials)
	}
	out, err := sysutil.DefaultRunner.RunWithTimeout("mount", 30*time.Second, "-t", kind, "-o", options, "--", source, dir)
	if err != nil {
		return "", fmt.Errorf("mount %s: %s", source, cmp.Or(filterMountErrors(string(out)), strings.TrimSpace(string(out)), err.Error()))
	}
	defer func() { _, _ = sysutil.DefaultRunner.RunWithTimeout("umount", 30*time.Second, "-l", dir) }()
	probe := filepath.Join(dir, ".webkvm-test-"+randHex(4))
	if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil {
		return "", fmt.Errorf("the share is mounted but cannot be written: %w", err)
	}
	_ = os.Remove(probe)
	return "the share can be mounted and written", nil
}

func smbCredentials(user, password string) []byte {
	return fmt.Appendf(nil, "username=%s\npassword=%s\n", user, password)
}

// smbOptions are the mount options of a share: a guest without credentials file.
func smbOptions(credentials string) string {
	who := "guest"
	if credentials != "" {
		who = "credentials=" + credentials
	}
	return who + ",uid=0,gid=0,file_mode=0600,dir_mode=0700,vers=3.0,nofail"
}

// mountSMBTarget mounts a CIFS share at mountpoint via a systemd .mount
// unit. With a username, credentials go in a root-only file (never a
// command line or targets.json); with no username, it's an anonymous
// guest mount. mountpoint is always validated by ValidateTargetPath in
// the only caller (Store.CreateTarget); targetID is always
// newID()-generated there too, never user input.
func mountSMBTarget(targetID, host, share, mountpoint, user, pass string) error {
	if strings.Contains(mountpoint, "..") {
		return fmt.Errorf("invalid mountpoint: traversal not allowed")
	}
	if err := validateNoControlChars(targetID, host, share, mountpoint, user, pass); err != nil {
		return err
	}
	if err := os.MkdirAll(mountpoint, 0755); err != nil { // lgtm[go/path-injection] - mountpoint validated, see func comment
		return fmt.Errorf("create mountpoint: %w", err)
	}
	share = strings.TrimPrefix(share, "/")

	credentials := ""
	if user != "" {
		if err := os.MkdirAll(backupCredentialsDir, 0755); err != nil {
			return fmt.Errorf("create credentials dir: %w", err)
		}
		credentials = backupCredentialsPath(targetID)
		if err := os.WriteFile(credentials, smbCredentials(user, pass), 0600); err != nil {
			return fmt.Errorf("write credentials: %w", err)
		}
	}

	unitName, err := mountUnitName(mountpoint)
	if err != nil {
		if user != "" {
			os.Remove(backupCredentialsPath(targetID))
		}
		return err
	}
	unitContent := fmt.Sprintf(`[Unit]
Description=WebKVM SMB backup target mount

[Mount]
What=//%s/%s
Where=%s
Type=cifs
Options=%s

[Install]
WantedBy=multi-user.target
`, host, share, mountpoint, smbOptions(credentials))

	if err := writeMountUnit(unitName, unitContent); err != nil {
		if user != "" {
			os.Remove(backupCredentialsPath(targetID))
		}
		return err
	}
	return nil
}

// The mounts of the host and how shares are mounted. The tests replace them.
var (
	hostMounts = diskstate.New()
	mountShare = func(t Target, password string) error {
		if err := shareServerAnswers(t); err != nil {
			return err
		}
		if t.Type == TargetNFS {
			return mountNFSTarget(t.Host, t.SourceDir, t.Path)
		}
		return mountSMBTarget(t.ID, t.Host, t.SourceDir, t.Path, t.Username, password)
	}
	unmountShare = func(t Target) error { return unmountTarget(t.ID, t.Path) }
)

// isShare reports whether WebKVM mounts the folder of the target itself.
func (t Target) isShare() bool {
	return (t.Type == TargetNFS || t.Type == TargetSMB) && t.Host != ""
}

// unmountTarget removes the mount of a share and its unit, if WebKVM made them.
// It does not wait for the server, which may be gone for good, nor for other
// programs with files open there, which can go on using them.
func unmountTarget(targetID, mountpoint string) error {
	unitName, err := mountUnitName(mountpoint)
	if err != nil {
		return err
	}
	if !isSelfManagedMount(mountpoint) {
		return nil
	}
	systemctl := func(args ...string) {
		if out, err := sysutil.DefaultRunner.RunWithTimeout("systemctl", 2*time.Minute, args...); err != nil {
			slog.Warn("backup_share_unmount", "path", mountpoint, "args", args, "err", err, "output", strings.TrimSpace(string(out)))
		}
	}
	// The automount goes first: without its mount unit it would stay armed, hide
	// the folder and answer every access with an error.
	automountName := strings.TrimSuffix(unitName, ".mount") + ".automount"
	if _, err := os.Stat(filepath.Join(unitDir, automountName)); err == nil {
		systemctl("disable", "--now", automountName)
	}
	if err := hostMounts.Detach(filepath.Clean(mountpoint)); err != nil {
		slog.Warn("backup_share_unmount", "err", err)
	}
	systemctl("stop", unitName)
	if hostMounts.Mounted(filepath.Clean(mountpoint)) {
		return fmt.Errorf("%w: something has files open in %s", ErrTargetBusy, mountpoint)
	}
	systemctl("disable", unitName)
	os.Remove(filepath.Join(unitDir, automountName))
	os.Remove(filepath.Join(unitDir, unitName))
	if cred := backupCredentialsPath(targetID); cred != "" {
		os.Remove(cred)
	}
	systemctl("daemon-reload")
	return nil
}

// mountUnitFile reads the systemd unit that mounts something at mountpoint, if
// /etc has one.
func mountUnitFile(mountpoint string) (content string, found bool) {
	unitName, err := mountUnitName(mountpoint)
	if err != nil {
		return "", false
	}
	unit, err := os.ReadFile(filepath.Join(unitDir, unitName))
	if err == nil {
		return string(unit), true
	}
	automountName := strings.TrimSuffix(unitName, ".mount") + ".automount"
	_, err = os.Stat(filepath.Join(unitDir, automountName))
	return "", err == nil
}

// isSelfManagedMount reports whether mountpoint has one of our own
// systemd .mount units, not one that the operator wrote.
// A leftover .automount without its .mount also counts as ours: that
// is exactly the broken state unmountTarget needs to be allowed to
// clean up.
func isSelfManagedMount(mountpoint string) bool {
	unit, found := mountUnitFile(mountpoint)
	return found && (unit == "" || strings.Contains(unit, "\nDescription=WebKVM "))
}

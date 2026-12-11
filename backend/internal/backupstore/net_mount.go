package backupstore

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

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
	out, err := exec.Command("systemd-escape", "--path", "--suffix=mount", mountpoint).Output()
	if err != nil {
		return "", fmt.Errorf("systemd-escape: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func writeMountUnit(unitName, unitContent string) error {
	unitPath := filepath.Join("/etc/systemd/system", unitName)
	if err := os.WriteFile(unitPath, []byte(unitContent), 0644); err != nil {
		return fmt.Errorf("write mount unit: %w", err)
	}
	if out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput(); err != nil {
		os.Remove(unitPath)
		return fmt.Errorf("daemon-reload: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("systemctl", "enable", "--now", unitName).CombinedOutput(); err != nil {
		// systemctl only reports "Job failed". The reason (bad credentials,
		// unreachable host, unsupported SMB version) is in the unit's journal.
		detail := mountFailureDetail(unitName)
		exec.Command("systemctl", "disable", unitName).Run() //nolint:errcheck
		os.Remove(unitPath)
		exec.Command("systemctl", "daemon-reload").Run() //nolint:errcheck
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
	out, err := exec.Command("journalctl", "-u", unitName, "--no-pager", "-o", "cat", "-n", "50").Output()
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
	unitContent := fmt.Sprintf(`[Unit]
Description=WebKVM NFS backup target mount

[Mount]
What=%s:%s
Where=%s
Type=nfs

[Install]
WantedBy=multi-user.target
`, host, remoteDir, mountpoint)
	return writeMountUnit(unitName, unitContent)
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

	options := "uid=0,gid=0,file_mode=0600,dir_mode=0700,vers=3.0"
	if user != "" {
		if err := os.MkdirAll(backupCredentialsDir, 0755); err != nil {
			return fmt.Errorf("create credentials dir: %w", err)
		}
		credPath := backupCredentialsPath(targetID)
		credContent := fmt.Sprintf("username=%s\npassword=%s\n", user, pass)
		if err := os.WriteFile(credPath, []byte(credContent), 0600); err != nil {
			return fmt.Errorf("write credentials: %w", err)
		}
		options = fmt.Sprintf("credentials=%s,%s", credPath, options)
	} else {
		options = "guest," + options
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
`, host, share, mountpoint, options)

	if err := writeMountUnit(unitName, unitContent); err != nil {
		if user != "" {
			os.Remove(backupCredentialsPath(targetID))
		}
		return err
	}
	return nil
}

// unmountTarget tears down a self-managed NFS/SMB mount at mountpoint,
// if one exists (identified by the deterministic unit name — no
// separate state file needed). A mountpoint with no matching unit is
// silently a no-op: it just wasn't one of ours (e.g. a plain local
// target, or an nfs/smb target the operator mounted by hand before
// this feature existed).
func unmountTarget(targetID, mountpoint string) error {
	unitName, err := mountUnitName(mountpoint)
	if err != nil {
		return err
	}
	unitPath := filepath.Join("/etc/systemd/system", unitName)
	if _, err := os.Stat(unitPath); os.IsNotExist(err) {
		return nil
	}
	// Tear down the .automount trigger before the .mount it points at.
	// Removing only the .mount leaves an enabled automount unit aimed at
	// a path whose backing unit no longer exists: systemd keeps it armed,
	// overlays an autofs on the directory, and every access fails with
	// "unit to trigger not loaded" — while the directory's real contents
	// are hidden behind the autofs mount. Deleting both is the only way
	// to actually release the path.
	automountName := strings.TrimSuffix(unitName, ".mount") + ".automount"
	exec.Command("systemctl", "disable", "--now", automountName).Run() //nolint:errcheck
	exec.Command("systemctl", "disable", "--now", unitName).Run()      //nolint:errcheck
	os.Remove(filepath.Join("/etc/systemd/system", automountName))
	os.Remove(unitPath)
	if cred := backupCredentialsPath(targetID); cred != "" {
		os.Remove(cred)
	}
	exec.Command("systemctl", "daemon-reload").Run() //nolint:errcheck
	return nil
}

// isSelfManagedMount reports whether mountpoint has one of our own
// systemd .mount units.
// A leftover .automount without its .mount also counts as ours: that
// is exactly the broken state unmountTarget needs to be allowed to
// clean up.
func isSelfManagedMount(mountpoint string) bool {
	unitName, err := mountUnitName(mountpoint)
	if err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join("/etc/systemd/system", unitName)); err == nil {
		return true
	}
	automountName := strings.TrimSuffix(unitName, ".mount") + ".automount"
	_, err = os.Stat(filepath.Join("/etc/systemd/system", automountName))
	return err == nil
}

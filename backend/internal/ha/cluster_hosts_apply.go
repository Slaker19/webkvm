package ha

import (
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"time"
)

// HostsFixResult describes what ApplyHostsFix did. BackupDir is the directory
// to pass to RevertHostsFix.
type HostsFixResult struct {
	HostsChanged  bool
	DropInWritten bool
	DropInSkipped string // reason when the drop-in was not written
	RealAddr      string
	BackupDir     string
}

const (
	hostsFixBackupFile   = "hosts"
	hostsFixDropInPrev   = "dropin.prev"
	hostsFixDropInAbsent = "dropin.absent"
)

// pickRealAddr returns the first routable IPv4 address of the node.
func pickRealAddr(addrs []netip.Addr) (netip.Addr, bool) {
	for _, a := range addrs {
		if a.Is4() && !a.IsLoopback() && !a.IsLinkLocalUnicast() && !a.IsUnspecified() {
			return a, true
		}
	}
	return netip.Addr{}, false
}

// ApplyHostsFix maps the own hostname to its real IPv4 address in HostsPath and,
// if cloud-init is present, installs the drop-in that stops it rewriting the
// file. Every file it changes is copied under backupRoot first.
func (e ClusterEnv) ApplyHostsFix(backupRoot string) (HostsFixResult, error) {
	var res HostsFixResult
	name, err := e.Hostname()
	if err != nil || name == "" {
		return res, errors.New("the local hostname is unknown")
	}
	if e.LocalIPs == nil {
		return res, errors.New("local addresses are not available")
	}
	ip, ok := pickRealAddr(e.LocalIPs())
	if !ok {
		return res, errors.New("no routable IPv4 address found on this node")
	}
	res.RealAddr = ip.String()

	dir := filepath.Join(backupRoot, "hosts-fix-"+time.Now().UTC().Format("20060102T150405.000000000"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return res, fmt.Errorf("backup directory: %w", err)
	}
	res.BackupDir = dir

	cur, err := os.ReadFile(e.HostsPath)
	if err != nil {
		return res, fmt.Errorf("read hosts: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, hostsFixBackupFile), cur, 0o600); err != nil {
		return res, fmt.Errorf("backup hosts: %w", err)
	}
	fixed, changed := CorrectHostsContent(string(cur), name, ip)
	if changed {
		if err := writeFileAtomic(e.HostsPath, []byte(fixed), 0o644); err != nil {
			return res, fmt.Errorf("write hosts: %w", err)
		}
		res.HostsChanged = true
	}

	if e.CloudInitDir == "" {
		res.DropInSkipped = "cloud-init directory not configured"
		return res, nil
	}
	if st, err := os.Stat(e.CloudInitDir); err != nil || !st.IsDir() {
		res.DropInSkipped = "cloud-init is not installed on this node"
		return res, nil
	}
	dropIn := filepath.Join(e.CloudInitDir, CloudInitHostsDropInName)
	prev, err := os.ReadFile(dropIn)
	switch {
	case err == nil:
		if err := os.WriteFile(filepath.Join(dir, hostsFixDropInPrev), prev, 0o600); err != nil {
			return res, fmt.Errorf("backup drop-in: %w", err)
		}
	case errors.Is(err, fs.ErrNotExist):
		if err := os.WriteFile(filepath.Join(dir, hostsFixDropInAbsent), nil, 0o600); err != nil {
			return res, fmt.Errorf("record drop-in absence: %w", err)
		}
	default:
		return res, fmt.Errorf("read drop-in: %w", err)
	}
	if err := writeFileAtomic(dropIn, []byte(CloudInitHostsDropIn()), 0o644); err != nil {
		return res, fmt.Errorf("write drop-in: %w", err)
	}
	res.DropInWritten = true
	return res, nil
}

// RevertHostsFix restores the files saved by ApplyHostsFix. backupDir must be a
// direct child of backupRoot: the directory name comes from the API, so the
// path is resolved through filepath.IsLocal before any file is opened.
func (e ClusterEnv) RevertHostsFix(backupRoot, backupDir string) error {
	rel, err := filepath.Rel(filepath.Clean(backupRoot), filepath.Clean(backupDir))
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return fmt.Errorf("backup directory %q is not inside %q", backupDir, backupRoot)
	}
	backupDir = filepath.Join(filepath.Clean(backupRoot), rel)
	saved, err := os.ReadFile(filepath.Join(backupDir, hostsFixBackupFile))
	if err != nil {
		return fmt.Errorf("read hosts backup: %w", err)
	}
	if err := writeFileAtomic(e.HostsPath, saved, 0o644); err != nil {
		return fmt.Errorf("restore hosts: %w", err)
	}
	if e.CloudInitDir == "" {
		return nil
	}
	dropIn := filepath.Join(e.CloudInitDir, CloudInitHostsDropInName)
	if prev, err := os.ReadFile(filepath.Join(backupDir, hostsFixDropInPrev)); err == nil {
		return writeFileAtomic(dropIn, prev, 0o644)
	}
	if _, err := os.Stat(filepath.Join(backupDir, hostsFixDropInAbsent)); err == nil {
		if err := os.Remove(dropIn); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove drop-in: %w", err)
		}
	}
	return nil
}

// writeFileAtomic writes to a temporary file in the same directory and renames
// it over path, so a crash never leaves a half-written hosts file.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".webkvm-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

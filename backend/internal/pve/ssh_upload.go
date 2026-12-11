package pve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
)

// Upload transfers localPath to remotePath over SFTP and verifies the
// written file size matches the local file. On failure it best-effort removes
// any partial remote file.
func (r *SSHRunner) Upload(ctx context.Context, localPath, remotePath string) error {
	src, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("open local %s: %w", localPath, err)
	}
	defer src.Close()

	fi, err := src.Stat()
	if err != nil {
		return fmt.Errorf("stat local %s: %w", localPath, err)
	}
	expectedSize := fi.Size()

	client, cleanup, err := r.dial(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	sc, err := sftp.NewClient(client)
	if err != nil {
		return fmt.Errorf("sftp: %w", err)
	}
	defer sc.Close()

	dst, err := sc.OpenFile(remotePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return fmt.Errorf("open remote %s: %w", remotePath, err)
	}

	written, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if copyErr != nil {
		_ = sc.Remove(remotePath)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("upload %s: %w", remotePath, copyErr)
	}
	if closeErr != nil {
		_ = sc.Remove(remotePath)
		return fmt.Errorf("close remote %s: %w", remotePath, closeErr)
	}
	if written != expectedSize {
		_ = sc.Remove(remotePath)
		return fmt.Errorf("upload %s: short write (%d of %d bytes)", remotePath, written, expectedSize)
	}

	rfi, err := sc.Stat(remotePath)
	if err != nil {
		_ = sc.Remove(remotePath)
		return fmt.Errorf("verify remote %s: %w", remotePath, err)
	}
	if rfi.Size() != expectedSize {
		_ = sc.Remove(remotePath)
		return fmt.Errorf("verify remote %s: size mismatch (got %d, want %d)", remotePath, rfi.Size(), expectedSize)
	}
	return nil
}

// RemoteFreeBytes queries available bytes on the mountpoint holding dir via `df -Pk`.
func (r *SSHRunner) RemoteFreeBytes(ctx context.Context, dir string) (int64, error) {
	clean, err := ValidateExportDir(dir)
	if err != nil {
		return 0, err
	}
	out, err := r.runExec(ctx, "LC_ALL=C df -Pk -- "+shellQuote(clean))
	if err != nil {
		return 0, err
	}
	freeBytes, ok := ParseDFOutput(out)
	if !ok {
		return 0, fmt.Errorf("could not parse df output for %s", clean)
	}
	return freeBytes, nil
}

// RemoteStatSize returns the size in bytes of remotePath via SFTP stat.
func (r *SSHRunner) RemoteStatSize(ctx context.Context, remotePath string) (int64, error) {
	client, cleanup, err := r.dial(ctx)
	if err != nil {
		return 0, err
	}
	defer cleanup()

	sc, err := sftp.NewClient(client)
	if err != nil {
		return 0, fmt.Errorf("sftp: %w", err)
	}
	defer sc.Close()

	fi, err := sc.Stat(remotePath)
	if err != nil {
		return 0, fmt.Errorf("stat remote %s: %w", remotePath, err)
	}
	return fi.Size(), nil
}

// RemoteRemove deletes a remote file over SFTP (best-effort cleanup).
func (r *SSHRunner) RemoteRemove(ctx context.Context, remotePath string) error {
	client, cleanup, err := r.dial(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	sc, err := sftp.NewClient(client)
	if err != nil {
		return fmt.Errorf("sftp: %w", err)
	}
	defer sc.Close()

	return sc.Remove(remotePath)
}

// VzdumpLXCFilename returns a Proxmox-compatible LXC backup filename:
// vzdump-lxc-<vmid>-<YYYY_MM_DD-HH_MM_SS>.tar.zst.
func VzdumpLXCFilename(vmid int, ts time.Time) string {
	return fmt.Sprintf("vzdump-lxc-%d-%s.tar.zst", vmid, ts.Format("2006_01_02-15_04_05"))
}

// ParseNextIDOutput parses the JSON output of `pvesh get /cluster/nextid --output-format json`.
func ParseNextIDOutput(out string) (int, error) {
	s := strings.TrimSpace(out)
	if s == "" {
		return 0, errors.New("empty nextid output")
	}
	var n int
	if err := json.Unmarshal([]byte(s), &n); err == nil && n > 0 {
		return n, nil
	}
	var str string
	if err := json.Unmarshal([]byte(s), &str); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(str)); err == nil && n > 0 {
			return n, nil
		}
	}
	return 0, fmt.Errorf("unexpected nextid output %q", snippet([]byte(s)))
}

// NextVMID obtains the next free Proxmox VMID using `pvesh get /cluster/nextid --output-format json`,
// falling back to probing `pct status` (and `qm status` if available) starting at 100.
func (r *SSHRunner) NextVMID(ctx context.Context) (int, error) {
	out, err := r.runExec(ctx, "pvesh get /cluster/nextid --output-format json")
	if err == nil {
		if id, perr := ParseNextIDOutput(out); perr == nil && id > 0 {
			return id, nil
		}
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}

	script := `set -u
command -v pct >/dev/null 2>&1 || { echo "pct not found" >&2; exit 1; }
id=100
while [ "$id" -lt 10000 ]; do
  if pct status "$id" >/dev/null 2>&1; then
    id=$((id + 1))
    continue
  fi
  if command -v qm >/dev/null 2>&1 && qm status "$id" >/dev/null 2>&1; then
    id=$((id + 1))
    continue
  fi
  printf '%s\n' "$id"
  exit 0
done
echo "no free vmid found" >&2
exit 1
`
	out, err = r.RunScript(ctx, script)
	if err != nil {
		return 0, err
	}
	id, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("unexpected free vmid output %q", snippet([]byte(out)))
	}
	return id, nil
}

// VMIDExists reports whether vmid already exists as an LXC container or QEMU VM on the node.
func (r *SSHRunner) VMIDExists(ctx context.Context, vmid int) (bool, error) {
	if vmid <= 0 {
		return false, fmt.Errorf("invalid vmid %d", vmid)
	}
	script := fmt.Sprintf(`set -u
if ! command -v pct >/dev/null 2>&1 && ! command -v qm >/dev/null 2>&1; then
  echo "pct and qm not found" >&2
  exit 1
fi
if command -v pct >/dev/null 2>&1 && pct status %d >/dev/null 2>&1; then
  echo EXISTS
elif command -v qm >/dev/null 2>&1 && qm status %d >/dev/null 2>&1; then
  echo EXISTS
else
  echo FREE
fi
`, vmid, vmid)
	out, err := r.RunScript(ctx, script)
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(out) {
	case "EXISTS":
		return true, nil
	case "FREE":
		return false, nil
	default:
		return false, fmt.Errorf("unexpected vmid status output %q", snippet([]byte(out)))
	}
}

package api

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"webkvm/internal/appliances"
	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/sysutil"
)

func verifyInstallerISO(path string, inst appliances.Installer) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != inst.Bytes {
		return fmt.Errorf("invalid installer ISO file or size")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return err
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != inst.SHA256 {
		return fmt.Errorf("installer ISO checksum mismatch")
	}
	return nil
}

// The ISO is shared installation media. The guest gets a separate, blank
// disk through the normal quota, ownership and publication path.
func (h *Handler) prepareInstaller(job, stage, id string, size int64) (string, error) {
	inst, ok := appliances.Installers[id]
	if !ok {
		return "", fmt.Errorf("no installer ISO for %q", id)
	}
	const pool = config.ISOPoolName
	if err := h.assertPoolPurpose(pool, compute.PoolPurposeISO); err != nil {
		return "", err
	}
	dir, err := h.compute.GetPoolPath(pool)
	if err != nil {
		return "", err
	}
	iso := filepath.Join(dir, inst.FileName())
	if _, err = os.Lstat(iso); os.IsNotExist(err) {
		tmp := filepath.Join(stage, "installer.iso")
		if _, err = secureDownloadWithProgress(job, inst.URL, tmp, time.Hour, inst.Bytes); err != nil {
			return "", err
		}
		if err = verifyInstallerISO(tmp, inst); err != nil {
			return "", err
		}
		f, err := moveFile(tmp, iso)
		if err != nil {
			return "", err
		}
		f.Close()
	}
	if err = verifyInstallerISO(iso, inst); err != nil {
		return "", err
	}
	if err = h.compute.RefreshPool(pool); err != nil {
		return "", err
	}
	_, err = sysutil.DefaultRunner.RunWithTimeout("qemu-img", 30*time.Second, "create", "-f", "qcow2", "--", filepath.Join(stage, "image.download"), fmt.Sprintf("%dG", size))
	return iso, err
}

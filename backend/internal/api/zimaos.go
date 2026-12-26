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

const zimaDigest = "f90a1982328bce0579adc448ae075772526f6bf416b534df3a6ee3452fb3eabf"

func verifyZimaISO(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != appliances.ZimaBytes {
		return fmt.Errorf("invalid ZimaOS ISO file or size")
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
	if fmt.Sprintf("%x", h.Sum(nil)) != zimaDigest {
		return fmt.Errorf("ZimaOS ISO checksum mismatch")
	}
	return nil
}

// The ISO is shared installation media. The guest gets a separate, blank
// disk through the normal quota, ownership and publication path.
func (h *Handler) prepareZimaInstaller(job, stage string, size int64) (string, error) {
	const pool = config.ISOPoolName
	if err := h.assertPoolPurpose(pool, compute.PoolPurposeISO); err != nil {
		return "", err
	}
	dir, err := h.compute.GetPoolPath(pool)
	if err != nil {
		return "", err
	}
	iso := filepath.Join(dir, filepath.Base(appliances.ZimaURL))
	if _, err = os.Lstat(iso); os.IsNotExist(err) {
		tmp := filepath.Join(stage, "installer.iso")
		if _, err = secureDownloadWithProgress(job, appliances.ZimaURL, tmp, time.Hour, appliances.ZimaBytes); err != nil {
			return "", err
		}
		if err = verifyZimaISO(tmp); err != nil {
			return "", err
		}
		f, err := moveFile(tmp, iso)
		if err != nil {
			return "", err
		}
		f.Close()
	}
	if err = verifyZimaISO(iso); err != nil {
		return "", err
	}
	if err = h.compute.RefreshPool(pool); err != nil {
		return "", err
	}
	_, err = sysutil.DefaultRunner.RunWithTimeout("qemu-img", 30*time.Second, "create", "-f", "qcow2", "--", filepath.Join(stage, "image.download"), fmt.Sprintf("%dG", size))
	return iso, err
}

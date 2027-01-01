package api

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestConvertToQcow2_MissingQemuImg(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err == nil {
		t.Skip("qemu-img is installed on this host; this test only covers the missing-binary path")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "in.raw")
	if err := os.WriteFile(src, []byte("fake"), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	dst := filepath.Join(dir, "out.qcow2")
	if convertToQcow2(src, dst, uploadedDiskMode) {
		t.Fatal("expected convertToQcow2 to return false when qemu-img is absent")
	}
}

func TestConvertToQcow2_Success(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed on this host")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "in.raw")
	if err := exec.Command("qemu-img", "create", "-f", "raw", src, "1M").Run(); err != nil {
		t.Fatalf("failed to create test fixture: %v", err)
	}
	dst := filepath.Join(dir, "out.qcow2")
	if !convertToQcow2(src, dst, uploadedDiskMode) {
		t.Fatal("expected convertToQcow2 to succeed")
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("expected output file to exist: %v", err)
	}
}

func TestConvertToQcow2_InvalidSource(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed on this host")
	}
	dir := t.TempDir()
	dst := filepath.Join(dir, "out.qcow2")
	if convertToQcow2(filepath.Join(dir, "does-not-exist.raw"), dst, uploadedDiskMode) {
		t.Fatal("expected convertToQcow2 to return false for a missing source file")
	}
}

func TestPrepareCatalogDisk(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed on this host")
	}
	t.Run("plain qcow2 keeps staged file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "image.download")
		if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", path, "8M").CombinedOutput(); err != nil {
			t.Fatalf("create fixture: %v (%s)", err, out)
		}
		got, info, err := prepareCatalogDisk(path, "qcow2")
		if err != nil || got != path || info.Format != "qcow2" || info.VirtualSize != 8<<20 {
			t.Fatalf("prepareCatalogDisk = %q, %+v, %v", got, info, err)
		}
	})
	t.Run("declared raw requires successful conversion", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "image.unpacked")
		if err := os.WriteFile(path, []byte("raw data"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, info, err := prepareCatalogDisk(path, "raw")
		if err != nil || got != path+".qcow2" || info.Format != "qcow2" {
			t.Fatalf("prepareCatalogDisk = %q, %+v, %v", got, info, err)
		}
		// The existing output makes the next conversion fail. The source
		// must never be returned as a candidate for publication.
		if got, _, err := prepareCatalogDisk(path, "raw"); err == nil || got != "" {
			t.Fatalf("conversion collision: path = %q, err = %v", got, err)
		}
	})
	t.Run("qcow2 declared as raw is not wrapped twice", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "image.unpacked")
		if out, err := exec.Command("qemu-img", "create", "-f", "qcow2", path, "8M").CombinedOutput(); err != nil {
			t.Fatalf("create fixture: %v (%s)", err, out)
		}
		got, info, err := prepareCatalogDisk(path, "raw")
		if err != nil || got != path || info.VirtualSize != 8<<20 {
			t.Fatalf("prepareCatalogDisk = %q, %+v, %v", got, info, err)
		}
	})
	t.Run("qcow2 magic alone is insufficient", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "image.download")
		if err := os.WriteFile(path, []byte("QFI\xfb"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, _, err := prepareCatalogDisk(path, "qcow2"); err == nil || got != "" {
			t.Fatalf("invalid image: path = %q, err = %v", got, err)
		}
	})
}

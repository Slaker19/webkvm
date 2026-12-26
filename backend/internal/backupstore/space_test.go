package backupstore

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"github.com/klauspost/compress/zstd"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestStagingSpace(t *testing.T) {
	d := t.TempDir()
	sizes := map[string]int64{"one": 1, "big": math.MaxInt64, "negative": -1}
	if err := checkSelectedSpace(d, []string{"one"}, sizes); err != nil {
		t.Fatal(err)
	}
	if err := checkSpace(d, math.MaxInt64); !errors.Is(err, ErrDiskFull) {
		t.Fatal(err)
	}
	for _, names := range [][]string{{"one", "big"}, {"negative"}, {"unknown"}} {
		if checkSelectedSpace(d, names, sizes) == nil {
			t.Fatal(names)
		}
	}
	if checkSpace(filepath.Join(d, "missing"), 1) == nil {
		t.Fatal("missing directory accepted")
	}
}
func TestRestoreSpaceBeforeExtraction(t *testing.T) {
	d := t.TempDir()
	f, err := os.Create(filepath.Join(d, "archive.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, name := range []string{"a", "b"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: 768 << 10, Mode: 0600}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(make([]byte, 768<<10)); err != nil {
			t.Fatal(err)
		}
	}
	for _, err := range []error{tw.Close(), gz.Close(), f.Close()} {
		if err != nil {
			t.Fatal(err)
		}
	}
	dest := t.TempDir()
	archive, err := os.Open(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	if err := scanRestoreArchive(archive, "archive.tar.gz", true, dest); err != nil {
		t.Fatal(err)
	}
	if small := os.Getenv("WEBKVM_TEST_SMALL_TMPFS"); small != "" {
		_, err := extractOne(t.Context(), Target{Path: d}, restoreFile{name: "archive.tar.gz"}, small)
		if !errors.Is(err, ErrDiskFull) {
			t.Fatal(err)
		}
		t.Log(err)
	}
}

func TestRepackSpaceBeforeConversion(t *testing.T) {
	small := os.Getenv("WEBKVM_TEST_SMALL_TMPFS")
	if small == "" {
		t.Skip("requires isolated 1 MiB test filesystem")
	}
	t.Setenv("TMPDIR", small)
	err := streamRepackedDisk(t.Context(), tar.NewWriter(io.Discard), os.Getenv("WEBKVM_TEST_IMAGE"), "disk.qcow2")
	if !errors.Is(err, ErrDiskFull) {
		t.Fatal(err)
	}
	t.Log(err)
}

func TestRestoreZstdStreaming(t *testing.T) {
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip(err)
	}
	d := t.TempDir()
	f, err := os.Create(filepath.Join(d, "archive.tar.zst"))
	if err != nil {
		t.Fatal(err)
	}
	z, err := zstd.NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(z)
	if err := tw.WriteHeader(&tar.Header{Name: "payload", Size: 3, Mode: 0600}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{tw.Close(), z.Close(), f.Close()} {
		if err != nil {
			t.Fatal(err)
		}
	}
	dest := t.TempDir()
	if _, err := extractOne(t.Context(), Target{Path: d}, restoreFile{name: "archive.tar.zst"}, dest); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "payload")); err != nil || string(b) != "abc" {
		t.Fatal(string(b), err)
	}
}

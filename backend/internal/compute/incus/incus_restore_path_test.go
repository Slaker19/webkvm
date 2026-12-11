package incus

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// D-02: the default container export is a zstd-wrapped Incus backup (gzip
// inside); Incus cannot unwrap zstd, so the outer layer must be removed first.
func TestIncusRestorePath(t *testing.T) {
	dir := t.TempDir()
	inner := []byte("\x1f\x8b\x08\x00inner-incus-backup")

	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(inner); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "export.tar.zst")
	if err := os.WriteFile(src, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	got, cleanup, err := incusRestorePath(src)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, inner) {
		t.Fatalf("unwrapped %q, want %q", out, inner)
	}
	cleanup()
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Fatalf("temporary file still present: %v", err)
	}

	plain := filepath.Join(dir, "export.tar.gz")
	if err := os.WriteFile(plain, inner, 0o600); err != nil {
		t.Fatal(err)
	}
	got, cleanup, err = incusRestorePath(plain)
	if err != nil {
		t.Fatal(err)
	}
	if got != plain {
		t.Fatalf("plain archive moved to %q", got)
	}
	cleanup()
	if _, err := os.Stat(plain); err != nil {
		t.Fatalf("cleanup removed the source: %v", err)
	}
}

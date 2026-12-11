package compute

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestIsIncusBackupArchiveCompressionLayers(t *testing.T) {
	makeTar := func(name string) []byte {
		t.Helper()
		var buf bytes.Buffer
		w := tar.NewWriter(&buf)
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	gzipData := func(data []byte) []byte {
		t.Helper()
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	zstdData := func(data []byte) []byte {
		t.Helper()
		var buf bytes.Buffer
		w, err := zstd.NewWriter(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	incus := makeTar("backup.yaml")
	for _, tc := range []struct {
		name string
		data []byte
		want bool
	}{
		{"zstd-gzip-incus", zstdData(gzipData(incus)), true},
		{"gzip-incus", gzipData(incus), true},
		{"zstd-domain", zstdData(makeTar("domain.xml")), false},
		{"plain-incus", incus, true},
		{"garbage", []byte("not an archive"), false},
		{"three-layers", gzipData(zstdData(gzipData(incus))), true},
		{"four-layers", gzipData(gzipData(zstdData(gzipData(incus)))), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "backup")
			if err := os.WriteFile(path, tc.data, 0600); err != nil {
				t.Fatal(err)
			}
			if got := isIncusBackupArchive(path); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

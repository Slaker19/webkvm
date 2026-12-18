package libvirt

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"webkvm/internal/sysutil"
)

func regressionImageCommand(t *testing.T, args ...string) {
	t.Helper()
	out, err := sysutil.DefaultRunner.RunWithTimeout("qemu-img", 20*time.Second, args...)
	if err != nil {
		t.Fatalf("fixture qemu-img %s: %v (%s)", args[0], err, out)
	}
}

func regressionImageMove(t *testing.T, relative bool) {
	t.Helper()
	src, dst := t.TempDir(), t.TempDir()
	t.Chdir(src)
	originalBase := filepath.Join(src, "base.raw")
	if err := os.WriteFile(originalBase, bytes.Repeat([]byte{'A'}, 1024*1024), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "base.raw"), bytes.Repeat([]byte{'B'}, 1024*1024), 0600); err != nil {
		t.Fatal(err)
	}
	ref := originalBase
	if relative {
		ref = "base.raw"
	}
	overlay := filepath.Join(src, "guest.qcow2")
	dest := filepath.Join(dst, "guest.qcow2")
	regressionImageCommand(t, "create", "-f", "qcow2", "-F", "raw", "-b", ref, overlay)
	regressionImageCommand(t, "compare", "-f", "qcow2", "-F", "raw", overlay, originalBase)
	if err := copyFile(overlay, dest); err != nil {
		t.Fatal(err)
	}
	// The shared-storage relocation path calls the actual helper on the new path.
	if err := flattenQcow2IfBacked(dest); err != nil {
		if relative {
			t.Log("relative backing chain rejected before repoint")
			return
		}
		t.Fatal(err)
	}
	regressionImageCommand(t, "check", "-f", "qcow2", dest)
	raw := filepath.Join(dst, "result.raw")
	regressionImageCommand(t, "convert", "-f", "qcow2", "-O", "raw", dest, raw)
	output, err := os.ReadFile(raw)
	if err != nil || len(output) != 1024*1024 {
		t.Fatalf("failed to read guest data, size=%d err=%v", len(output), err)
	}
	if !bytes.Equal(output, bytes.Repeat([]byte{'A'}, len(output))) {
		t.Fatalf("relative backing=%t: copy and flatten succeeded, qemu-img check passed, guest data changed from A to %c in %d bytes", relative, output[0], bytes.Count(output, []byte{'B'}))
	}
}
func TestRegressionRelativeBacking(t *testing.T)        { regressionImageMove(t, true) }
func TestRegressionControlAbsoluteBacking(t *testing.T) { regressionImageMove(t, false) }

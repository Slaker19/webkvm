package incus

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWalkDirBytesSumsRegularFilesOnly(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "b.txt"), []byte("1234567"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A symlink must not be followed: otherwise one link doubles the pool.
	if err := os.Symlink(filepath.Join(root, "a.txt"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	got, ok := walkDirBytes(root, 5*time.Second, 1000)
	if !ok {
		t.Fatal("walk should complete")
	}
	if got != 12 {
		t.Fatalf("bytes: got %d, want 12", got)
	}
}

func TestWalkDirBytesGivesUpAtTheBudget(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := walkDirBytes(root, 5*time.Second, 1); ok {
		t.Fatal("a partial walk must report ok=false, never a short number")
	}
}

func TestDirUsageBytesRefusesTheWholeFilesystem(t *testing.T) {
	for _, root := range []string{"", "/", "/./"} {
		if _, ok := dirUsageBytes(root); ok {
			t.Errorf("%q must not be walked as a pool", root)
		}
	}
}

func TestDirUsageBytesCachesUntilForgotten(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a"), []byte("12"), 0o644); err != nil {
		t.Fatal(err)
	}
	if used, ok := dirUsageBytes(root); !ok || used != 2 {
		t.Fatalf("first walk: %d, %v", used, ok)
	}
	if err := os.WriteFile(filepath.Join(root, "b"), []byte("34"), 0o644); err != nil {
		t.Fatal(err)
	}
	if used, _ := dirUsageBytes(root); used != 2 {
		t.Fatalf("the cache should answer within the TTL, got %d", used)
	}
	forgetDirUsage(root)
	if used, _ := dirUsageBytes(root); used != 4 {
		t.Fatalf("after forgetting, got %d", used)
	}
}

// A pool whose folder is gone (unmounted disk) must report "unknown", never
// a confident "0 B used".
func TestDirUsageBytesMissingRootIsUnknown(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone")
	if used, ok := dirUsageBytes(missing); ok {
		t.Fatalf("missing root reported used=%d ok=true, want ok=false", used)
	}
}

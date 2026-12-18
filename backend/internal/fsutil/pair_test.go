package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecoverPairAfterFirstRename(t *testing.T) {
	for _, committed := range []bool{false, true} {
		d := t.TempDir()
		a, b := filepath.Join(d, "a"), filepath.Join(d, "b")
		for name, data := range map[string]string{a: "new", b: "old", a + ".rollback": "old", b + ".tmp": "new"} {
			if err := os.WriteFile(name, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		want := "old"
		if committed {
			if err := os.Rename(b+".tmp", b); err != nil {
				t.Fatal(err)
			}
			want = "new"
		}
		if err := RecoverPair(a, b); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{a, b} {
			data, err := os.ReadFile(path)
			if err != nil || string(data) != want {
				t.Fatalf("%s=%q, want %q: %v", path, data, want, err)
			}
		}
	}
}

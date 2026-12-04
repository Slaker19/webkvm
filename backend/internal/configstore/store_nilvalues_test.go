package configstore

import (
	"os"
	"path/filepath"
	"testing"
)

// A config.json without a "values" key must load with defaults, not panic.
func TestLoadConfigWithoutValuesKey(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := New(dir, Schema{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if s.values == nil {
		t.Fatal("values must be non-nil after load")
	}
}

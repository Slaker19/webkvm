package backupstore

import (
	"strings"
	"testing"
)

func TestRestoreMissingZstd(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := extractOne(t.Context(), Target{}, restoreFile{name: "a.tar.zst"}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "install zstd") {
		t.Fatal(err)
	}
}

package api

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadIncusBootstrap(t *testing.T) {
	dir := t.TempDir()
	if got := readIncusBootstrap(dir); got != nil {
		t.Fatalf("expected nil without status file, got %+v", got)
	}
	full := filepath.Join(dir, "incus-bootstrap")
	if err := os.MkdirAll(full, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(full, "status.json"), []byte(`{"state":"ready","message":"ok","updated_at":"2026-12-30T00:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got := readIncusBootstrap(dir)
	if got == nil || got.State != "ready" || got.Message != "ok" {
		t.Fatalf("unexpected status: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(full, "status.json"), []byte(`{bad`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readIncusBootstrap(dir); got != nil {
		t.Fatalf("invalid JSON should return nil, got %+v", got)
	}
}

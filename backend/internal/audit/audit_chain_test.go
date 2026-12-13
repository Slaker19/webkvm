package audit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeEntries(t *testing.T, path string, n int) {
	t.Helper()
	l, err := New(path)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	for i := 0; i < n; i++ {
		l.Log(Entry{User: "admin", Action: "vm.start", Resource: "vm-1"})
	}
	if err := l.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestAuditChainVerifiesAndDetectsEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	writeEntries(t, path, 3)

	res := Verify(path)
	if !res.OK || res.Checked != 3 || res.LastSeq != 3 {
		t.Fatalf("expected intact chain, got %+v", res)
	}

	// Edit the action of the second line: the stored hash no longer matches.
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	lines[1] = strings.Replace(lines[1], "vm.start", "vm.delete", 1)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if res := Verify(path); res.OK || res.Reason != "entry hash mismatch" {
		t.Fatalf("expected edit detection, got %+v", res)
	}
}

func TestAuditChainDetectsTruncationAgainstSeal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	writeEntries(t, path, 3)

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if err := os.WriteFile(path, []byte(strings.Join(lines[:2], "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	res := Verify(path)
	if res.OK || res.Reason != "entries missing since last seal" {
		t.Fatalf("expected truncation detection, got %+v", res)
	}
}

func TestAuditChainContinuesAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	writeEntries(t, path, 2)
	writeEntries(t, path, 1)

	res := Verify(path)
	if !res.OK || res.Checked != 3 || res.LastSeq != 3 {
		t.Fatalf("expected three chained entries, got %+v", res)
	}
}

func TestAuditChainFlagsMissingSeal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	writeEntries(t, path, 2)
	if err := os.Remove(path + ".seal"); err != nil {
		t.Fatal(err)
	}
	res := Verify(path)
	if res.OK || res.Reason != "seal missing" {
		t.Fatalf("expected missing-seal detection, got %+v", res)
	}
}

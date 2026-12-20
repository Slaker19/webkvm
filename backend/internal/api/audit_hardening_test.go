package api

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"webkvm/internal/models"
)

func TestSanitizeRequestID(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"valid uuid", "550e8400-e29b-41d4-a716-446655440000", "550e8400-e29b-41d4-a716-446655440000"},
		{"empty", "", ""},
		{"max length 64", strings.Repeat("a", 64), strings.Repeat("a", 64)},
		{"too long 65", strings.Repeat("a", 65), ""},
		{"huge 5000", strings.Repeat("x", 5000), ""},
		{"whitespace rejected", "req id", ""},
		{"control rejected", "req\x07id", ""},
		{"non-ascii rejected", "req-café", ""},
	}
	for _, tc := range cases {
		if got := sanitizeRequestID(tc.in); got != tc.want {
			t.Errorf("%s: sanitizeRequestID(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestIsValidSnapshotName(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		valid bool
	}{
		{"simple", "pre-upgrade", true},
		{"dotted", "snap.2026_12-20", true},
		{"max length 64", "s" + strings.Repeat("a", 63), true},
		{"too long 65", "s" + strings.Repeat("a", 64), false},
		{"empty", "", false},
		{"leading dash", "-snap", false},
		{"leading dot", ".snap", false},
		{"slash", "a/b", false},
		{"space", "pre upgrade", false},
	}
	for _, tc := range cases {
		if got := isValidSnapshotName(tc.in); got != tc.valid {
			t.Errorf("%s: isValidSnapshotName(%q) = %v, want %v", tc.name, tc.in, got, tc.valid)
		}
	}
}

func TestWantsDeleteDisks(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"", false},
		{"disks=false", false},
		{"disks=0", false},
		{"disks=true", true},
		{"disks=1", true},
		{"delete_disks=true", true},
		{"delete_disks=1", true},
		{"deleteDisks=true", true},
		{"deleteDisks=1", true},
	}
	for _, tc := range cases {
		q, err := url.ParseQuery(tc.raw)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.raw, err)
		}
		if got := wantsDeleteDisks(q); got != tc.want {
			t.Errorf("wantsDeleteDisks(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

type hangingStartBackend struct {
	startupBackend
	release chan struct{}
}

func (b *hangingStartBackend) StartDomain(string) error {
	<-b.release
	return nil
}

func TestWorkloadStarterTimesOutOnHungBackend(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	be := &hangingStartBackend{
		startupBackend: startupBackend{vms: []models.VM{{ID: "hung", State: models.VMStateShutoff}}},
		release:        release,
	}
	starter := &WorkloadStarter{be: be, timeout: 40 * time.Millisecond}
	start := time.Now()
	err := starter.Start("hung")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("Start blocked too long: %s", time.Since(start))
	}
}

func TestIsDiskOnlySnapshotRevertErr(t *testing.T) {
	if isDiskOnlySnapshotRevertErr(nil) {
		t.Fatal("nil error must not match")
	}
	if !isDiskOnlySnapshotRevertErr(errors.New("Invalid target domain state 'disk-snapshot'. Refusing snapshot reversion")) {
		t.Fatal("expected disk-snapshot revert error to match")
	}
	if isDiskOnlySnapshotRevertErr(errors.New("permission denied")) {
		t.Fatal("unrelated error must not match")
	}
}

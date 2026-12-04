package api

import (
	"os/exec"
	"testing"
)

func TestSourceCommitAPIFollowsConfiguredUpstream(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "--initial-branch=local")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "initial")
	git("remote", "add", "fork", "git@github.com:example/webkvm.git")
	git("update-ref", "refs/remotes/fork/maintenance/stable", "HEAD")
	git("branch", "--set-upstream-to=fork/maintenance/stable")

	want := "https://api.github.com/repos/example/webkvm/git/ref/heads/maintenance/stable"
	if got := sourceCommitAPI(t.Context(), dir); got != want {
		t.Fatalf("sourceCommitAPI = %q, want %q", got, want)
	}
	git("remote", "set-url", "fork", "https://example.com/example/webkvm.git")
	if got := sourceCommitAPI(t.Context(), dir); got != "" {
		t.Errorf("unsupported remote must not fall back to main: %q", got)
	}
}

// rc4 is numerically newer than the last stable release: the panel offered a
// downgrade to v0.1.15-fix01 because the source checkout's commit label was
// "local".
func TestUpdateAvailableDoesNotOfferDowngrade(t *testing.T) {
	if updateAvailable("v0.1.15-fix01", "0.1.16-rc4", "local", "abc123", false) {
		t.Fatal("rc4 must not be offered a downgrade in release mode either")
	}
}

func TestUpdateAvailableOffersNewerRelease(t *testing.T) {
	if !updateAvailable("v0.1.16", "0.1.15", "abc", "def", false) {
		t.Fatal("a newer release must be offered")
	}
	if !updateAvailable("v0.1.15-fix01", "0.1.15", "abc", "def", false) {
		t.Fatal("a -fix release must be offered")
	}
}

func TestUpdateAvailableSourceUsesCommitForVersionedBuilds(t *testing.T) {
	if !updateAvailable("v0.1.15-fix01", "0.1.16-rc8", "local", "5b76bdf", true) {
		t.Error("a locally built release candidate must keep the source updater available")
	}
	if !updateAvailable("v0.1.16", "0.1.16", "26e938f", "5b76bdf", true) {
		t.Error("a new commit must be offered even if the release version did not change")
	}
	if updateAvailable("v0.1.16", "0.1.16-rc8", "5b76bdfc6a669f9c46f27c8ada607496b8ad80d7", "5b76bdf", true) {
		t.Error("a source build already at the latest commit must not offer an update")
	}
}

func TestUpdateAvailableDevCheckout(t *testing.T) {
	if !updateAvailable("v0.1.15", "dev", "abc", "def", true) {
		t.Fatal("a dev checkout behind main must be offered an update")
	}
	if updateAvailable("v0.1.15", "dev", "abc", "abc", true) {
		t.Fatal("a dev checkout at the latest commit must not nag")
	}
}

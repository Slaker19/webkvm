package api

import (
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func sourceUpdateCheckout(t *testing.T) (string, func(...string)) {
	t.Helper()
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
	return dir, git
}

type updateRoundTripper func(*http.Request) (*http.Response, error)

func (f updateRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func updateResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestSystemStatusReleaseUpdate(t *testing.T) {
	for _, tc := range []struct {
		name, current, tag string
		available          bool
	}{
		{"same version", "0.1.16", "v0.1.16", false},
		{"RC to final", "0.1.16-rc8", "v0.1.16", true},
		{"RC must not downgrade", "0.1.16-rc8", "v0.1.15-fix01", false},
		{"fix upgrade", "0.1.16-fix01", "v0.1.16-fix02", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: updateRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != "https://api.github.com/repos/Slaker19/webkvm/releases/latest" {
					t.Errorf("release check made an unexpected request: %s", req.URL)
					return updateResponse(http.StatusOK, `{"object":{"sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}`), nil
				}
				return updateResponse(http.StatusOK, fmt.Sprintf(`{"tag_name":%q,"target_commitish":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, tc.tag)), nil
			})}
			si := SystemInfo{Backend: BackendInfo{Version: tc.current}, BuildCommit: "ccccccc"}
			si.checkUpdate(t.Context(), client, t.TempDir())
			if si.UpdateMode != "release" || !si.UpdateCheckOK || si.UpdateAvail != tc.available ||
				si.Latest != strings.TrimPrefix(tc.tag, "v") || si.LatestCommit != "" {
				t.Fatalf("unexpected release result: %+v", si)
			}
		})
	}
}

func TestSystemStatusReleaseLookupFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"rate limit", http.StatusTooManyRequests, `{"message":"API rate limit exceeded"}`},
		{"timeout", 0, ""},
		{"missing tag", http.StatusOK, `{}`},
		{"pre-release tag", http.StatusOK, `{"tag_name":"v0.1.17-rc1"}`},
		{"unsupported release tag", http.StatusOK, `{"tag_name":"v0.1.16-fix"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Timeout: 10 * time.Millisecond, Transport: updateRoundTripper(func(req *http.Request) (*http.Response, error) {
				if tc.status == 0 {
					<-req.Context().Done()
					return nil, req.Context().Err()
				}
				return updateResponse(tc.status, tc.body), nil
			})}
			si := SystemInfo{BuildCommit: "aaaaaaa"}
			si.checkUpdate(t.Context(), client, "")
			if si.UpdateMode != "release" || si.UpdateCheckOK || si.UpdateAvail ||
				si.Latest != "" || si.LatestCommit != "" || si.BuildCommit != "aaaaaaa" {
				t.Fatalf("failed lookup must remain unknown: %+v", si)
			}
		})
	}
}

func TestSystemStatusSourceUsesOnlyTheConfiguredUpstream(t *testing.T) {
	dir, git := sourceUpdateCheckout(t)
	const sha = "5b76bdfc6a669f9c46f27c8ada607496b8ad80d7"
	for _, tc := range []struct {
		name, installed    string
		status             int
		checked, available bool
	}{
		{"same version, different commit", "26e938f", http.StatusOK, true, true},
		{"installed upstream (short SHA)", "5b76bdf", http.StatusOK, true, false},
		{"installed upstream (full SHA)", sha, http.StatusOK, true, false},
		{"unknown installed commit", "", http.StatusOK, false, false},
		{"local build without commit", "local", http.StatusOK, false, false},
		{"upstream rate limited", "26e938f", http.StatusForbidden, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: updateRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != "https://api.github.com/repos/example/webkvm/git/ref/heads/maintenance/stable" {
					t.Fatalf("source check made an unexpected request: %s", req.URL)
				}
				return updateResponse(tc.status, fmt.Sprintf(`{"object":{"sha":%q}}`, sha)), nil
			})}
			si := SystemInfo{Backend: BackendInfo{Version: "0.1.16"}, BuildCommit: tc.installed}
			si.checkUpdate(t.Context(), client, dir)
			wantCommit := ""
			if tc.status == http.StatusOK {
				wantCommit = "5b76bdf"
			}
			if si.UpdateMode != "source" || si.UpdateCheckOK != tc.checked || si.UpdateAvail != tc.available ||
				si.Latest != "" || si.LatestCommit != wantCommit {
				t.Fatalf("unexpected source result: %+v", si)
			}
		})
	}

	git("remote", "set-url", "fork", "https://example.com/example/webkvm.git")
	client := &http.Client{Transport: updateRoundTripper(func(req *http.Request) (*http.Response, error) {
		t.Fatalf("unsupported upstream must not fall back to %s", req.URL)
		return nil, nil
	})}
	si := SystemInfo{BuildCommit: "5b76bdf"}
	si.checkUpdate(t.Context(), client, dir)
	if si.UpdateMode != "source" || si.UpdateCheckOK || si.UpdateAvail || si.LatestCommit != "" {
		t.Fatalf("unsupported upstream must remain unknown in source mode: %+v", si)
	}
}

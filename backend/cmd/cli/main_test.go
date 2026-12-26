package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"webkvm/internal/auth"
)

func TestParseFlags_BothFormats(t *testing.T) {
	args := []string{
		"--name", "vm1",
		"--ram=2048",
		"--disk=50",
		"--enabled",
		"extra-pos1",
		"extra-pos2",
	}

	flags, pos := parseFlags(args)
	if flags["name"] != "vm1" {
		t.Errorf("got name %q, want %q", flags["name"], "vm1")
	}
	if flags["ram"] != "2048" {
		t.Errorf("got ram %q, want %q", flags["ram"], "2048")
	}
	if flags["disk"] != "50" {
		t.Errorf("got disk %q, want %q", flags["disk"], "50")
	}
	if flags["enabled"] != "true" {
		t.Errorf("got enabled %q, want %q", flags["enabled"], "true")
	}
	if len(pos) != 2 || pos[0] != "extra-pos1" || pos[1] != "extra-pos2" {
		t.Errorf("got pos %+v, want [extra-pos1 extra-pos2]", pos)
	}
}

func TestParseFlags_BoolFlagBeforePositional(t *testing.T) {
	// Case 1: disks wipe --yes /dev/sdb
	flags, pos := parseFlags([]string{"--yes", "/dev/sdb"})
	if flags["yes"] != "true" {
		t.Errorf("got yes %q, want true", flags["yes"])
	}
	if len(pos) != 1 || pos[0] != "/dev/sdb" {
		t.Errorf("got pos %+v, want [/dev/sdb]", pos)
	}

	// Case 2: disks probe --deep /mnt/image.qcow2
	flags, pos = parseFlags([]string{"--deep", "/mnt/image.qcow2"})
	if flags["deep"] != "true" {
		t.Errorf("got deep %q, want true", flags["deep"])
	}
	if len(pos) != 1 || pos[0] != "/mnt/image.qcow2" {
		t.Errorf("got pos %+v, want [/mnt/image.qcow2]", pos)
	}

	// Case 3: disks init --nofail false /dev/sdb
	flags, pos = parseFlags([]string{"--nofail", "false", "/dev/sdb"})
	if flags["nofail"] != "false" {
		t.Errorf("got nofail %q, want false", flags["nofail"])
	}
	if len(pos) != 1 || pos[0] != "/dev/sdb" {
		t.Errorf("got pos %+v, want [/dev/sdb]", pos)
	}
}

func TestResolveToken_WithSessionEpochAndMCP(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)

	jwtSecret := "super-secure-secret-key-32-chars-long!"
	if err := os.WriteFile(filepath.Join(dir, "jwt.key"), []byte(jwtSecret), 0600); err != nil {
		t.Fatal(err)
	}

	// Create users.json with admin session_epoch = 5
	users := []map[string]any{
		{
			"username":      "admin",
			"session_epoch": 5,
		},
	}
	uBytes, err := json.Marshal(users)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "users.json"), uBytes, 0600); err != nil {
		t.Fatal(err)
	}

	tokenStr := resolveToken("https://127.0.0.1:8080", "")
	if tokenStr == "" {
		t.Fatal("expected resolveToken to generate a local token, got empty string")
	}

	// Validate the minted token with the auth package
	authMgr := auth.NewManager(jwtSecret, nil)
	claims, err := authMgr.ValidateToken(tokenStr)
	if err != nil {
		t.Fatalf("ValidateToken failed on minted token: %v", err)
	}

	if claims.Username != "admin" {
		t.Errorf("got username %q, want admin", claims.Username)
	}
	if claims.Role != "admin" {
		t.Errorf("got role %q, want admin", claims.Role)
	}
	if claims.SessionEpoch != 5 {
		t.Errorf("got SessionEpoch %d, want 5 (must match admin's epoch in users.json)", claims.SessionEpoch)
	}
	if claims.MustChangePassword {
		t.Errorf("expected MustChangePassword to be false")
	}
}

func TestToInt(t *testing.T) {
	if toInt(nil) != 0 {
		t.Error("expected 0 for nil")
	}
	if toInt(float64(42)) != 42 {
		t.Error("expected 42 for float64")
	}
	if toInt(int64(100)) != 100 {
		t.Error("expected 100 for int64")
	}
	if toInt(int(5)) != 5 {
		t.Error("expected 5 for int")
	}
	if toInt("12345") != 12345 {
		t.Error("expected 12345 for string")
	}
	if toInt("invalid") != 0 {
		t.Error("expected 0 for invalid string")
	}
}

func TestCachedTokensByOrigin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir, err := tokenConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(dir, "token")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("old-session"), 0600); err != nil {
		t.Fatal(err)
	}

	for server, token := range map[string]string{
		"https://FIRST.example:443/": "first-session",
		"https://second.example":     "second-session",
	} {
		key, err := serverOrigin(server)
		if err != nil {
			t.Fatal(err)
		}
		path, err := tokenConfigPath(key)
		if err != nil {
			t.Fatal(err)
		}
		if err := cacheToken(path, token); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0077 != 0 {
			t.Error("cached session is accessible to other users")
		}
	}
	for _, tc := range []struct{ server, explicit, want string }{
		{"https://first.example/subpath", "", "first-session"},
		{"https://second.example/", "", "second-session"},
		{"https://third.example", "", ""},
		{"https://first.example:444", "", ""},
		{"http://first.example", "", ""},
		{"https://first.example", "explicit-token", "explicit-token"},
	} {
		if got := resolveToken(tc.server, tc.explicit); got != tc.want {
			t.Errorf("resolveToken(%q) = %q, want %q", tc.server, got, tc.want)
		}
	}
	if err := clearCachedTokens(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Errorf("logout did not remove the legacy token: %v", err)
	}
	for _, server := range []string{"https://first.example", "https://second.example"} {
		if resolveToken(server, "") != "" {
			t.Errorf("logout left a cached session for %s", server)
		}
	}
}

func TestLoginCachesSessionCookie(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/auth/login" {
			t.Errorf("unexpected login request: %s %s", r.Method, r.URL.Path)
		}
		http.SetCookie(w, &http.Cookie{Name: "webkvm_session", Value: "example-session"})
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()
	if err := runLogin(srv.URL, false, []string{"test-user", "test-password"}); err != nil {
		t.Fatal(err)
	}
	key, err := serverOrigin(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	path, err := tokenConfigPath(key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "example-session" {
		t.Fatalf("session cookie was not saved in the server's cache: %v", err)
	}
}

func TestHealthOmitsAuthorization(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("public health request carried Authorization")
		}
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()
	if _, err := newClient(srv.URL, "test-token", false).get("/api/health"); err != nil {
		t.Fatal(err)
	}
}

func TestClientRedirectOrigin(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("client followed a redirect to a different origin")
	}))
	defer other.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/authorized", http.StatusTemporaryRedirect)
		case "/authorized":
			if r.Header.Get("Authorization") != "Bearer test-token" {
				t.Error("same-origin redirect lost Authorization")
			}
		case "/api/auth/login", "/other":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		}
	}))
	defer srv.Close()

	c := newClient(srv.URL, "test-token", false)
	if _, err := c.get("/same"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.get("/other"); err == nil || !strings.Contains(err.Error(), "different server origin") {
		t.Fatalf("expected cross-origin redirect to be rejected, got %v", err)
	}
	t.Setenv("HOME", t.TempDir())
	if err := runLogin(srv.URL, false, []string{"test-user", "test-password"}); err == nil || !strings.Contains(err.Error(), "different server origin") {
		t.Fatalf("expected cross-origin login redirect to be rejected, got %v", err)
	}
}

func TestAuthenticatedClientDoesNotDowngrade(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("authenticated client retried over plain HTTP")
	}))
	defer srv.Close()
	c := newClient("https://"+strings.TrimPrefix(srv.URL, "http://"), "test-token", true)
	if _, err := c.get("/api/host"); err == nil {
		t.Fatal("expected HTTPS request to fail without retrying over HTTP")
	}
}

func TestNewClient(t *testing.T) {
	c := newClient("https://127.0.0.1:8080", "test-token", true)
	if c.server != "https://127.0.0.1:8080" {
		t.Errorf("got server %q, want https://127.0.0.1:8080", c.server)
	}
	if c.token != "test-token" {
		t.Errorf("got token %q, want test-token", c.token)
	}
	if !c.insecure {
		t.Errorf("expected insecure to be true")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestClientPreservesHTTPSOnSchemeMismatch(t *testing.T) {
	const server = "https://webkvm.example"
	for _, tc := range []struct {
		name     string
		insecure bool
	}{
		{name: "strict"},
		{name: "skip certificate verification", insecure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(server, "test-token", tc.insecure)
			c.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Scheme != "https" {
					t.Fatalf("unexpected request scheme: %s", req.URL.Scheme)
				}
				return nil, http.ErrSchemeMismatch
			})
			for range 2 {
				_, err := c.post("/api/settings", map[string]string{"key": "value"})
				if !errors.Is(err, http.ErrSchemeMismatch) {
					t.Fatalf("expected scheme mismatch error, got %v", err)
				}
			}
			if c.server != server {
				t.Errorf("server changed to %q, want %q", c.server, server)
			}
		})
	}
}

// TestClient_SchemeFlipRetry is a regression test for GitHub issue #5: a
// plain-HTTP backend guessed as https made every request die with
// "http: server gave HTTP response to HTTPS client". A client without
// credentials may flip the scheme once and remember it.
func TestClient_SchemeFlipRetry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := newClient("https://"+strings.TrimPrefix(srv.URL, "http://"), "", true)
	out, err := c.get("/api/health")
	if err != nil {
		t.Fatalf("scheme flip retry failed: %v", err)
	}
	if !strings.Contains(string(out), `"ok":true`) {
		t.Errorf("got body %q", out)
	}
	if !strings.HasPrefix(c.server, "http://") {
		t.Errorf("expected remembered scheme http://, got %q", c.server)
	}
}

func TestClient_DoesNotRetryHTTPSOverHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected plaintext request: %s %s", r.Method, r.URL.Path)
	}))
	defer srv.Close()
	c := newClient("https://"+strings.TrimPrefix(srv.URL, "http://"), "test-token", false)
	if _, err := c.get("/api/health"); err == nil {
		t.Fatal("expected an HTTPS request to a plain HTTP listener to fail")
	}
}

func TestClientRejectsHTTPSDowngradeRedirect(t *testing.T) {
	c := newClient("https://webkvm.example", "test-token", false)
	c.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" {
			t.Fatalf("unexpected request scheme: %s", req.URL.Scheme)
		}
		return &http.Response{
			StatusCode: http.StatusTemporaryRedirect,
			Header:     http.Header{"Location": {"http://webkvm.example/api/settings"}},
			Body:       http.NoBody,
		}, nil
	})
	_, err := c.post("/api/settings", map[string]string{"key": "value"})
	if err == nil || !strings.Contains(err.Error(), "refusing redirect from HTTPS to HTTP") {
		t.Fatalf("expected downgrade redirect error, got %v", err)
	}
}

func TestClient_RejectsHTTPSRedirectToHTTP(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected plaintext request: %s %s", r.Method, r.URL.Path)
	}))
	defer plain.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	// Exercise the shared redirect policy even when TLS verification is disabled.
	if err := runLogin(srv.URL, true, []string{"test-user", "test-password"}); err == nil ||
		!strings.Contains(err.Error(), "refusing redirect from HTTPS to HTTP") {
		t.Fatalf("expected login to reject the downgrade, got %v", err)
	}
}

// TestDetectLocalServer covers the config.json autodetection that lets
// webkvm-cli work on a custom port / plain HTTP without --server (issue #5).
func TestDetectLocalServer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)

	// No config.json yet -> historical default.
	if got := detectLocalServer(); got != "https://127.0.0.1:8080" {
		t.Errorf("missing config: got %q, want https://127.0.0.1:8080", got)
	}

	write := func(values map[string]any) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"values": values})
		if err := os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Plain HTTP, custom port, wildcard bind not dialable -> loopback.
	write(map[string]any{"server.port": 9000.0, "server.bind_addr": "0.0.0.0"})
	if got := detectLocalServer(); got != "http://127.0.0.1:9000" {
		t.Errorf("plain http: got %q, want http://127.0.0.1:9000", got)
	}

	// TLS pair present -> https on the configured bind.
	write(map[string]any{
		"server.port": 9443.0, "server.bind_addr": "192.168.50.40",
		"server.tls_cert": "/opt/webkvm/certs/webkvm.crt",
		"server.tls_key":  "/opt/webkvm/certs/webkvm.key",
	})
	if got := detectLocalServer(); got != "https://192.168.50.40:9443" {
		t.Errorf("tls: got %q, want https://192.168.50.40:9443", got)
	}
}

// captureStdout runs fn with os.Stdout redirected to a pipe and returns
// everything written to it.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	_ = w.Close()
	data, _ := io.ReadAll(r)
	return string(data)
}

// TestRunImages_Cloud_ReportsCachedStatus is a regression test for a bug
// found during a live audit: runImages("cloud") read img["is_local"] /
// img["size"], but GET /api/images/cloud-base (image_hub.go
// CloudBaseImage) actually serializes is_cached / size_bytes. The
// mismatched keys always evaluated to zero-value ("No" / "-"), silently
// hiding the cached status and size of every image regardless of
// whether it was actually downloaded to disk.
func TestRunImages_Cloud_ReportsCachedStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/images/cloud-base" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"id":"alpine-3.24","name":"Alpine Linux 3.24","is_cached":true,"size_bytes":183697408},
			{"id":"debian-13","name":"Debian 13","is_cached":false,"size_bytes":0}
		]`))
	}))
	defer srv.Close()

	c := newClient(srv.URL, "", false)
	out := captureStdout(t, func() {
		if err := runImages(c, []string{"images", "cloud"}); err != nil {
			t.Fatalf("runImages returned error: %v", err)
		}
	})

	if !strings.Contains(out, "alpine-3.24") || !strings.Contains(out, "Yes (Cached)") {
		t.Errorf("expected cached alpine-3.24 to show 'Yes (Cached)', got:\n%s", out)
	}
	if !strings.Contains(out, "175.2 MB") {
		t.Errorf("expected size 175.2 MB for the cached image, got:\n%s", out)
	}
	if !strings.Contains(out, "debian-13") {
		t.Errorf("expected debian-13 row present, got:\n%s", out)
	}
	// The uncached row must NOT accidentally read "Yes (Cached)".
	lines := strings.Split(out, "\n")
	for _, line := range lines {
		if strings.Contains(line, "debian-13") && strings.Contains(line, "Yes (Cached)") {
			t.Errorf("debian-13 (is_cached=false) incorrectly reported as cached: %q", line)
		}
	}
}

// TestRunVMs_Show_DiskAndNetworkFields is a regression test for a bug
// found during a live audit: runVMs("show") read dm["dev"] (models.DiskInfo
// has no such key — it's "target") and nm["network"] unconditionally
// (models.NetIface leaves Network empty for bridge NICs, the normal KVM
// case, putting the bridge name in Source instead). Both always printed
// <nil>/blank for real VMs regardless of the actual disk/network data.
func TestRunVMs_Show_DiskAndNetworkFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/vms/audit-poc-1" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"audit-poc-1","name":"audit-poc-1","type":"vm","state":"shutoff",
			"vcpus":1,"ram_mb":1024,"disk_gb":5,"autostart":false,
			"disks":[
				{"device":"disk","bus":"virtio","target":"vda","name":"audit-poc-1.qcow2","pool":"webkvm-disks","size_gb":5,"type":"file"},
				{"device":"cdrom","bus":"sata","target":"sda","name":"seed-audit-poc-1.iso","type":"file"}
			],
			"networks":[
				{"mac":"52:54:00:fb:97:1a","network":"","model":"virtio","type":"bridge","source":"vmbr0"}
			]
		}`))
	}))
	defer srv.Close()

	c := newClient(srv.URL, "", false)
	out := captureStdout(t, func() {
		if err := runVMs(c, []string{"vms", "show", "audit-poc-1"}); err != nil {
			t.Fatalf("runVMs returned error: %v", err)
		}
	})

	if !strings.Contains(out, "vda") || !strings.Contains(out, "audit-poc-1.qcow2") {
		t.Errorf("expected disk target/name to be rendered, got:\n%s", out)
	}
	if strings.Contains(out, "<nil>") {
		t.Errorf("output must never leak Go's <nil> formatting, got:\n%s", out)
	}
	if !strings.Contains(out, "vmbr0") {
		t.Errorf("expected bridge source vmbr0 to be rendered for the network line, got:\n%s", out)
	}
}

// TestRunVMs_Create_NoStateInResponse is a regression test for a bug
// found during a live audit: POST /api/vms (CreateVM) only ever answers
// {id, name[, password, password_warning]} — there is no "state" key in
// the response. runVMs("create") unconditionally printed
// created["state"], so every single successful create — VM or container
// — reported "state: <nil>" instead of anything useful.
func TestRunVMs_Create_NoStateInResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"audit-poc-ct1","name":"audit-poc-ct1"}`))
	}))
	defer srv.Close()

	c := newClient(srv.URL, "", false)
	out := captureStdout(t, func() {
		if err := runVMs(c, []string{"vms", "create", "--name", "audit-poc-ct1", "--type", "container"}); err != nil {
			t.Fatalf("runVMs returned error: %v", err)
		}
	})

	if strings.Contains(out, "<nil>") {
		t.Errorf("output must never leak Go's <nil> formatting, got:\n%s", out)
	}
	if !strings.Contains(out, "audit-poc-ct1") {
		t.Errorf("expected the created id to be reported, got:\n%s", out)
	}
}

// jobServer answers an asynchronous request with a job that ends after a few
// polls, and records the body that started it.
func jobServer(t *testing.T, end string) (c *client, body *map[string]any) {
	t.Helper()
	var polls int
	body = &map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			if err := json.NewDecoder(r.Body).Decode(body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"job":"vm_1"}`))
		case r.URL.Path != "/api/jobs/vm_1":
			_, _ = w.Write([]byte(`{"id":"u-1","name":"web"}`))
		case polls < 2:
			polls++
			_, _ = w.Write([]byte(`{"status":"running"}`))
		default:
			_, _ = w.Write([]byte(end))
		}
	}))
	t.Cleanup(srv.Close)
	return newClient(srv.URL, "", false), body
}

func TestCloneWaitsForItsJob(t *testing.T) {
	c, body := jobServer(t, `{"status":"done","result":{"id":"u-2"}}`)
	out := captureStdout(t, func() {
		if err := runVMs(c, []string{"vms", "clone", "u-1", "--linked", "--pool", "fast"}); err != nil {
			t.Fatal(err)
		}
	})
	if (*body)["name"] != "web-clone" || (*body)["pool"] != "fast" || (*body)["linked"] != true {
		t.Errorf("asked for %v", *body)
	}
	if !strings.Contains(out, "web-clone") || !strings.Contains(out, "u-2") {
		t.Errorf("printed %q", out)
	}
	c, _ = jobServer(t, `{"status":"done","result":{"id":"u-2"}}`)
	jsonOutput = true
	out = captureStdout(t, func() {
		if err := runVMs(c, []string{"vms", "clone", "u-1"}); err != nil {
			t.Error(err)
		}
	})
	jsonOutput = false
	if !json.Valid([]byte(out)) || !strings.Contains(out, "u-2") {
		t.Errorf("with --json printed %q", out)
	}
	c, body = jobServer(t, `{"status":"error","error":"no space left"}`)
	err := runVMs(c, []string{"vms", "clone", "u-1", "--name", "copy"})
	if (*body)["name"] != "copy" || err == nil || !strings.Contains(err.Error(), "no space left") {
		t.Errorf("asked for %v, err = %v", *body, err)
	}
}

func TestDeepDiskProbeWaitsForItsResult(t *testing.T) {
	var polled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"vm_7","name":"disk-probe","status":"running"}`))
			return
		}
		polled = r.URL.Path == "/api/jobs/vm_7"
		_, _ = w.Write([]byte(`{"status":"done","result":{"path":"/d.qcow2","format":"qcow2","os":"Debian 13"}}`))
	}))
	defer srv.Close()
	out := captureStdout(t, func() {
		if err := runHostDisks(newClient(srv.URL, "", false), []string{"probe", "/d.qcow2", "--deep"}); err != nil {
			t.Error(err)
		}
	})
	if !polled || !strings.Contains(out, "Debian 13") {
		t.Errorf("printed %q", out)
	}
}

func TestSnapshotCreateReportsHowItsJobEnds(t *testing.T) {
	c, _ := jobServer(t, `{"status":"error","error":"the disks are busy"}`)
	err := runVMs(c, []string{"vms", "snapshot", "u-1", "create", "s1"})
	if err == nil || !strings.Contains(err.Error(), "the disks are busy") {
		t.Errorf("err = %v", err)
	}
	c, _ = jobServer(t, `{"status":"done","result":{"name":"s1"}}`)
	if err := runVMs(c, []string{"vms", "snapshot", "u-1", "create", "s1"}); err != nil {
		t.Error(err)
	}
}

func TestNetworksCreateSendsItsOptions(t *testing.T) {
	c, body := jobServer(t, "")
	if err := runNetworks(c, []string{"networks", "create", "lan", "--kind", "nat", "--cidr", "10.9.0.1/24", "--dhcp"}); err != nil {
		t.Fatal(err)
	}
	if (*body)["name"] != "lan" || (*body)["kind"] != "nat" || (*body)["cidr"] != "10.9.0.1/24" || (*body)["dhcp"] != true {
		t.Errorf("asked for %v", *body)
	}
}

// These tables were always empty: the server wraps its lists in an object.
func TestBackupCommands(t *testing.T) {
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answers := map[string]string{
			"GET /api/backup/targets": `{"targets":[
				{"id":"t_1","name":"nightly","type":"local","path":"/mnt/backup","enabled":true},
				{"id":"t_2","name":"offsite","type":"sftp","path":"/srv","host":"nas","enabled":false},
				{"id":"t_3","name":"twice","type":"s3","bucket":"copies","path":"web"},
				{"id":"t_4","name":"twice","type":"pbs","repository":"root@pam@pbs:store"}]}`,
			"GET /api/backup/jobs": `{"jobs":[{"id":"j_1","target_id":"t_1","status":"error","error":"disk full",
				"started_at":"2026-12-24T06:00:00Z","size":5242880}]}`,
			"GET /api/backup/schedules":          `{"schedules":[{"id":"s_1","name":"daily","target_id":"t_2","cron":"0 3 * * *","enabled":true}]}`,
			"POST /api/backup/targets/t_1/run":   `{"job":{"id":"j_2"}}`,
			"POST /api/backup/targets/t_1/prune": `{"status":"pruned","removed":3}`,
		}
		asked = r.Method + " " + r.URL.Path
		answer, ok := answers[asked]
		if !ok {
			http.Error(w, asked, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	c := newClient(srv.URL, "", false)

	for args, want := range map[string][]string{
		"targets":       {"nightly", "/mnt/backup", "nas:/srv", "copies/web", "root@pam@pbs:store"},
		"jobs":          {"j_1", "nightly", "disk full", "5 MiB", "2026-12-24 06:00 UTC"},
		"schedules":     {"daily", "offsite", "0 3 * * *"},
		"run nightly":   {"j_2"},
		"run t_1":       {"j_2"},
		"prune nightly": {"3 old runs"},
	} {
		out := captureStdout(t, func() {
			if err := runBackup(c, append([]string{"backup"}, strings.Fields(args)...)); err != nil {
				t.Errorf("backup %s: %v", args, err)
			}
		})
		for _, text := range want {
			if !strings.Contains(out, text) {
				t.Errorf("backup %s does not show %q:\n%s", args, text, out)
			}
		}
	}
	for target, want := range map[string]string{"missing": "no backup target", "twice": "t_3, t_4"} {
		if err := runBackup(c, []string{"backup", "run", target}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("backup run %s: %v", target, err)
		}
	}
}

func TestUnexpectedAnswersAreErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()
	if err := runNetworks(newClient(srv.URL, "", false), []string{"networks", "list"}); err == nil {
		t.Error("an answer with another shape looks like an empty list")
	}
}

func TestSettingsSet(t *testing.T) {
	var sent map[string]map[string]any
	answer := `{"applied":["k"]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"schema":{"fields":[{"key":"n","type":"int"},{"key":"b","type":"bool"},
				{"key":"s","type":"string"},{"key":"l","type":"list"},{"key":"j","type":"json"}]}}`))
			return
		}
		sent = nil
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	c := newClient(srv.URL, "", false)

	for _, tc := range []struct {
		key, raw string
		want     any
	}{
		{"n", "17", 17.0},
		{"b", "true", true},
		{"s", "1234", "1234"},
		{"s", "true", "true"},
		{"l", "10.0.0.0/8, 192.168.0.0/16", []any{"10.0.0.0/8", "192.168.0.0/16"}},
		{"l", "", []any{}},
		{"j", `{"a":1}`, map[string]any{"a": 1.0}},
	} {
		if err := runSettings(c, []string{"settings", "set", tc.key, tc.raw}); err != nil {
			t.Fatalf("%s %q: %v", tc.key, tc.raw, err)
		}
		if got := sent["values"][tc.key]; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s %q was sent as %#v", tc.key, tc.raw, got)
		}
	}
	for key, raw := range map[string]string{"n": "many", "b": "maybe", "j": "{", "missing": "1"} {
		sent = nil
		if err := runSettings(c, []string{"settings", "set", key, raw}); err == nil || sent != nil {
			t.Errorf("%s %q: err %v, sent %v", key, raw, err, sent)
		}
	}
	// The server says which values it rejects in a 200 answer.
	answer = `{"applied":null,"failed":{"n":"must be >= 5"}}`
	if err := runSettings(c, []string{"settings", "set", "n", "1"}); err == nil || !strings.Contains(err.Error(), "must be >= 5") {
		t.Errorf("a rejected value: %v", err)
	}
}

func TestAutostartTurnsOnAndOff(t *testing.T) {
	c, body := jobServer(t, "")
	for word, want := range map[string]bool{"on": true, "off": false} {
		if err := runVMs(c, []string{"vms", "autostart", "u-1", word}); err != nil {
			t.Fatal(err)
		}
		if (*body)["enabled"] != want {
			t.Errorf("autostart %s asked for %v", word, *body)
		}
	}
	if err := runVMs(c, []string{"vms", "autostart", "u-1", "yes"}); err == nil {
		t.Error("an unknown word was taken for off")
	}
}

// Merging or moving a disk answers when it is done, long after the limit for
// reads.
func TestChangesOutliveTheReadTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := newClient(srv.URL, "", false)
	c.http.Timeout = 50 * time.Millisecond
	if _, err := c.get("/api/health"); err == nil {
		t.Error("a read has no limit")
	}
	if _, err := c.del("/api/vms/u-1/snapshots/s1"); err != nil {
		t.Error(err)
	}
}

// TestRunVMs_Delete_DisksFlag is a regression test for a gap found during
// a live audit: "vms delete" never sent ?disks=true, so it always left
// the VM's qcow2/cloud-init-seed ISO orphaned on the storage pool — the
// only way to reach full cleanup (matching the web UI's "also delete its
// disks" checkbox) was to call the API directly, bypassing the CLI.
func TestRunVMs_Delete_DisksFlag(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/api/vms/audit-poc-1" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"disks_deleted":["audit-poc-1.qcow2"],"disks_kept":[]}`))
	}))
	defer srv.Close()

	c := newClient(srv.URL, "", false)
	out := captureStdout(t, func() {
		if err := runVMs(c, []string{"vms", "delete", "audit-poc-1", "--disks"}); err != nil {
			t.Fatalf("runVMs returned error: %v", err)
		}
	})

	if gotQuery != "disks=true" {
		t.Errorf("expected DELETE request with ?disks=true, got query %q", gotQuery)
	}
	if !strings.Contains(out, "disks deleted") || !strings.Contains(out, "audit-poc-1.qcow2") {
		t.Errorf("expected disks_deleted to be reported, got:\n%s", out)
	}
}

// TestRunVMs_Delete_WithoutDisksFlag confirms the historical behavior
// (disks kept by default) is unchanged when --disks is not passed.
func TestRunVMs_Delete_WithoutDisksFlag(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := newClient(srv.URL, "", false)
	if err := runVMs(c, []string{"vms", "delete", "audit-poc-1"}); err != nil {
		t.Fatalf("runVMs returned error: %v", err)
	}
	if gotQuery != "" {
		t.Errorf("expected no query string without --disks, got %q", gotQuery)
	}
}

// TestRunImages_Containers_ParsesEnvelope is a regression test for a bug
// found during a live audit: GET /api/vms/incus-images returns an
// envelope object ({images, host_arch, incus_enabled} —
// models.IncusImagesResponse), not a bare array. runImages("containers")
// used to unmarshal the response directly into []map[string]any, which
// silently failed (leaving the slice nil) and printed an empty table
// even when locally cached container images existed.
func TestRunImages_Containers_ParsesEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/vms/incus-images" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"images": [
				{"ref":"9fe03de4c231","label":"Debian 13 (Trixie)","is_local":true,"arch":"x86_64"},
				{"ref":"images:alpine/3.24","label":"Alpine Linux 3.24","is_local":false,"arch":"x86_64 / arm64"}
			],
			"host_arch": "x86_64",
			"incus_enabled": true
		}`))
	}))
	defer srv.Close()

	c := newClient(srv.URL, "", false)
	out := captureStdout(t, func() {
		if err := runImages(c, []string{"images", "containers"}); err != nil {
			t.Fatalf("runImages returned error: %v", err)
		}
	})

	if !strings.Contains(out, "9fe03de4c231") || !strings.Contains(out, "Local Cache") {
		t.Errorf("expected locally cached image row, got:\n%s", out)
	}
	if !strings.Contains(out, "images:alpine/3.24") || !strings.Contains(out, "Remote") {
		t.Errorf("expected remote image row, got:\n%s", out)
	}
}

func TestParseExpiry(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	for in, want := range map[string]int64{
		"never":            0,
		"72h":              now.Add(72 * time.Hour).Unix(),
		"30d":              now.AddDate(0, 0, 30).Unix(),
		"2027-01-31":       time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC).Unix(),
		"2027-01-31 18:00": time.Date(2027, 1, 31, 18, 0, 0, 0, time.UTC).Unix(),
	} {
		if got, err := parseExpiry(in, now); err != nil || got != want {
			t.Errorf("parseExpiry(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0d", "-5h", "tomorrow"} {
		if _, err := parseExpiry(in, now); err == nil {
			t.Errorf("parseExpiry(%q) should fail", in)
		}
	}
}

package pve

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func TestValidateBrowsePath(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantPath string
		wantRoot bool
		wantErr  bool
	}{
		{name: "empty", raw: "", wantPath: "", wantRoot: true},
		{name: "root", raw: "/", wantPath: "/", wantRoot: true},
		{name: "double slash cleans to root", raw: "//", wantPath: "/", wantRoot: true},
		{name: "valid dir", raw: "/var/tmp", wantPath: "/var/tmp"},
		{name: "valid trailing slash", raw: "/var/tmp/", wantPath: "/var/tmp"},
		{name: "valid spaces", raw: "/mnt/my backups", wantPath: "/mnt/my backups"},
		{name: "valid double dot inside name", raw: "/var/tmp/..cache", wantPath: "/var/tmp/..cache"},
		{name: "valid prefix similar to denied", raw: "/devtmp", wantPath: "/devtmp"},
		{name: "valid nested dir named dev", raw: "/mnt/dev", wantPath: "/mnt/dev"},
		{name: "relative path", raw: "var/tmp", wantErr: true},
		{name: "dotdot alone", raw: "..", wantErr: true},
		{name: "dotdot traversal", raw: "/var/tmp/../etc", wantErr: true},
		{name: "dotdot at end", raw: "/var/tmp/..", wantErr: true},
		{name: "deny /proc", raw: "/proc", wantErr: true},
		{name: "deny /proc sub", raw: "/proc/1/fd", wantErr: true},
		{name: "deny /sys", raw: "/sys", wantErr: true},
		{name: "deny /sys sub", raw: "/sys/fs/cgroup", wantErr: true},
		{name: "deny /dev", raw: "/dev", wantErr: true},
		{name: "deny /dev sub", raw: "/dev/shm", wantErr: true},
		{name: "control NUL", raw: "/tmp\x00evil", wantErr: true},
		{name: "control LF", raw: "/tmp\nevil", wantErr: true},
		{name: "control CR", raw: "/tmp\revil", wantErr: true},
		{name: "control TAB", raw: "/tmp\tevil", wantErr: true},
		{name: "control DEL", raw: "/tmp\x7fevil", wantErr: true},
		{name: "too long", raw: "/" + strings.Repeat("a", 4096), wantErr: true},
		{name: "max len ok", raw: "/" + strings.Repeat("a", 4095), wantPath: "/" + strings.Repeat("a", 4095)},
		{name: "invalid utf8", raw: string([]byte{'/', 0xff, 0xfe}), wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotPath, gotRoot, err := ValidateBrowsePath(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got path=%q root=%v", tc.raw, gotPath, gotRoot)
				}
				if !errors.Is(err, ErrInvalidBrowsePath) {
					t.Fatalf("expected ErrInvalidBrowsePath, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.raw, err)
			}
			if gotPath != tc.wantPath || gotRoot != tc.wantRoot {
				t.Fatalf("got (%q, %v), want (%q, %v)", gotPath, gotRoot, tc.wantPath, tc.wantRoot)
			}
		})
	}
}

func TestValidateExportDir(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "empty rejected", raw: "", wantErr: true},
		{name: "spaces rejected", raw: "   ", wantErr: true},
		{name: "relative rejected", raw: "dump", wantErr: true},
		{name: "dotdot rejected", raw: "/var/tmp/../dump", wantErr: true},
		{name: "proc rejected", raw: "/proc", wantErr: true},
		{name: "valid path", raw: "/var/lib/vz/dump/", want: "/var/lib/vz/dump"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateExportDir(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseLSOutput(t *testing.T) {
	raw := "file.txt\nzeta/\n.hidden/\nlink@\nalpha/\n./\n../\nbeta/\r\n"
	entries := ParseLSOutput(raw, "/mnt")
	want := []BrowseEntry{
		{Name: ".hidden", Path: "/mnt/.hidden"},
		{Name: "alpha", Path: "/mnt/alpha"},
		{Name: "beta", Path: "/mnt/beta"},
		{Name: "zeta", Path: "/mnt/zeta"},
	}
	if len(entries) != len(want) {
		t.Fatalf("got %d entries (%+v), want %+v", len(entries), entries, want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Errorf("entry[%d] = %+v, want %+v", i, entries[i], want[i])
		}
	}

	// Verify 500-entry cap and sorting.
	var b strings.Builder
	for i := 550; i >= 1; i-- {
		fmt.Fprintf(&b, "dir-%03d/\n", i)
	}
	capped := ParseLSOutput(b.String(), "/mnt")
	if len(capped) != 500 {
		t.Fatalf("got %d entries, want 500 cap", len(capped))
	}
	if capped[0].Name != "dir-001" || capped[499].Name != "dir-500" {
		t.Fatalf("unexpected sort/cap bounds: first=%q last=%q", capped[0].Name, capped[499].Name)
	}
}

func TestParseDFOutput(t *testing.T) {
	tests := []struct {
		name   string
		out    string
		want   int64
		wantOK bool
	}{
		{
			name:   "standard posix output",
			out:    "Filesystem     1024-blocks      Used Available Capacity Mounted on\n/dev/nvme0n1p2   104857600  20971520  83886080      20% /\n",
			want:   83886080 * 1024,
			wantOK: true,
		},
		{
			name:   "mountpoint with spaces",
			out:    "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sdb1 2000 500 1500 25% /mnt/usb backup\n",
			want:   1500 * 1024,
			wantOK: true,
		},
		{
			name:   "empty",
			out:    "",
			wantOK: false,
		},
		{
			name:   "header only",
			out:    "Filesystem 1024-blocks Used Available Capacity Mounted on\n",
			wantOK: false,
		},
		{
			name:   "negative available",
			out:    "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 100 105 -5 105% /\n",
			wantOK: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseDFOutput(tc.out)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("got (%d, %v), want (%d, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestShellQuote(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"", "''"},
		{"/var/tmp", "'/var/tmp'"},
		{"/mnt/it's here", `'/mnt/it'\''s here'`},
		{"$(touch /pwn)", "'$(touch /pwn)'"},
		{"/a;rm -rf /", "'/a;rm -rf /'"},
	}
	for _, tc := range tests {
		if got := shellQuote(tc.in); got != tc.want {
			t.Errorf("shellQuote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestVzdumpLXCFilename(t *testing.T) {
	ts := time.Date(2026, 12, 9, 17, 30, 45, 0, time.UTC)
	got := VzdumpLXCFilename(104, ts)
	want := "vzdump-lxc-104-2026_12_09-17_30_45.tar.zst"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestParseNextIDOutput(t *testing.T) {
	tests := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{"105\n", 105, false},
		{`"108"` + "\n", 108, false},
		{"", 0, true},
		{"0", 0, true},
		{"-5", 0, true},
		{"not-json", 0, true},
	}
	for _, tc := range tests {
		got, err := ParseNextIDOutput(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseNextIDOutput(%q): expected error, got %d", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("ParseNextIDOutput(%q) = (%d, %v), want (%d, nil)", tc.in, got, err, tc.want)
		}
	}
}

func TestListGuestsAndPreflightIncludeSnapshotNames(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api2/json/cluster/resources":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id": "lxc/101", "vmid": 101, "name": "adguard",
					"node": "pve1", "status": "running", "type": "lxc",
					"maxcpu": 2, "maxmem": 1073741824, "maxdisk": 8589934592,
				}},
			})
		case "/api2/json/nodes/pve1/lxc/101/snapshot":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"name": "before-upgrade"},
					{"name": "clean-install"},
					{"name": "current"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	host, portStr, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	api, err := NewAPIClient(host, atoi(t, portStr), "u@pve!t", "secret", true)
	if err != nil {
		t.Fatal(err)
	}
	guests, err := api.ListGuests(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(guests) != 1 {
		t.Fatalf("want 1 guest, got %d", len(guests))
	}
	if guests[0].Snapshots != 2 {
		t.Fatalf("Snapshots = %d, want 2", guests[0].Snapshots)
	}
	if strings.Join(guests[0].SnapshotNames, ",") != "before-upgrade,clean-install" {
		t.Fatalf("SnapshotNames = %v", guests[0].SnapshotNames)
	}

	warn := snapshotWarning(Options{Snapshots: guests[0].Snapshots, SnapshotNames: guests[0].SnapshotNames})
	if !strings.Contains(warn, "before-upgrade") || !strings.Contains(warn, "no se migran") {
		t.Fatalf("unexpected snapshot warning: %q", warn)
	}
}

type fakeSSHExecHandler func(cmd string, stdin string) (stdout string, stderr string, exitCode int)

func startFakeSSHServer(t *testing.T, execFn fakeSSHExecHandler) (*SSHRunner, func()) {
	t.Helper()
	dir := t.TempDir()

	// Host key.
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}

	// Client key.
	_, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pemBlock, err := ssh.MarshalPrivateKey(clientPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(pemBlock), 0o600); err != nil {
		t.Fatal(err)
	}
	clientPub, err := ssh.NewPublicKey(clientPriv.Public())
	if err != nil {
		t.Fatal(err)
	}

	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if string(key.Marshal()) == string(clientPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unauthorized key")
		},
	}
	cfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port := atoi(t, portStr)

	knownHostsPath := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(knownHostsPath, []byte(knownHostsLine(host, port, hostSigner.PublicKey())+"\n"), 0o600); err != nil {
		ln.Close()
		t.Fatal(err)
	}

	var mu sync.Mutex
	var conns []net.Conn
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			tc, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, tc)
			mu.Unlock()
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				sconn, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				defer sconn.Close()
				wg.Add(1)
				go func() {
					defer wg.Done()
					ssh.DiscardRequests(reqs)
				}()
				for newChan := range chans {
					if newChan.ChannelType() != "session" {
						_ = newChan.Reject(ssh.UnknownChannelType, "unknown channel type")
						continue
					}
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					wg.Add(1)
					go func(ch ssh.Channel, in <-chan *ssh.Request) {
						defer wg.Done()
						defer ch.Close()
						for req := range in {
							switch req.Type {
							case "exec":
								if len(req.Payload) < 4 {
									_ = req.Reply(false, nil)
									return
								}
								cmdLen := binary.BigEndian.Uint32(req.Payload[:4])
								if int(cmdLen)+4 > len(req.Payload) {
									_ = req.Reply(false, nil)
									return
								}
								cmd := string(req.Payload[4 : 4+cmdLen])
								_ = req.Reply(true, nil)
								var stdinBytes []byte
								if cmd == "bash -s" {
									stdinBytes, _ = io.ReadAll(ch)
								}
								stdout, stderr, code := execFn(cmd, string(stdinBytes))
								if stdout != "" {
									_, _ = io.WriteString(ch, stdout)
								}
								if stderr != "" {
									_, _ = io.WriteString(ch.Stderr(), stderr)
								}
								status := ssh.Marshal(struct{ Status uint32 }{uint32(code)})
								_, _ = ch.SendRequest("exit-status", false, status)
								return
							case "subsystem":
								if len(req.Payload) < 4 {
									_ = req.Reply(false, nil)
									return
								}
								subLen := binary.BigEndian.Uint32(req.Payload[:4])
								if int(subLen)+4 > len(req.Payload) {
									_ = req.Reply(false, nil)
									return
								}
								sub := string(req.Payload[4 : 4+subLen])
								if sub != "sftp" {
									_ = req.Reply(false, nil)
									return
								}
								_ = req.Reply(true, nil)
								srv, err := sftp.NewServer(ch)
								if err != nil {
									return
								}
								_ = srv.Serve()
								return
							default:
								if req.WantReply {
									_ = req.Reply(false, nil)
								}
							}
						}
					}(ch, chReqs)
				}
			}(tc)
		}
	}()

	stop := func() {
		_ = ln.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	}
	t.Cleanup(stop)

	return &SSHRunner{
		User:           "root",
		Host:           host,
		Port:           port,
		KeyPath:        keyPath,
		KnownHostsPath: knownHostsPath,
	}, stop
}

func TestSSHRunnerBrowseAndUploadAndVMIDWithFakeSSH(t *testing.T) {
	remoteDir := t.TempDir()
	var dfFail bool
	var slowMode bool
	var pveshFail bool

	runner, _ := startFakeSSHServer(t, func(cmd, stdin string) (string, string, int) {
		if slowMode {
			time.Sleep(300 * time.Millisecond)
		}
		switch {
		case cmd == "LC_ALL=C ls -1Ap -- '/mnt'":
			return "readme.txt\niso/\nbackups/\n", "", 0
		case cmd == "LC_ALL=C df -Pk -- '/mnt'":
			if dfFail {
				return "", "df: permission denied", 1
			}
			return "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 102400 10240 92160 10% /mnt\n", "", 0
		case cmd == "LC_ALL=C df -Pk -- '/mnt/backups'":
			return "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 102400 10240 51200 50% /mnt\n", "", 0
		case cmd == "pvesh get /cluster/nextid --output-format json":
			if pveshFail {
				return "", "pvesh failed", 1
			}
			return `"112"` + "\n", "", 0
		case cmd == "bash -s" && strings.Contains(stdin, "pct status"):
			if strings.Contains(stdin, "echo EXISTS") {
				if strings.Contains(stdin, "pct status 105") {
					return "EXISTS\n", "", 0
				}
				return "FREE\n", "", 0
			}
			return "107\n", "", 0
		default:
			return "", "unexpected cmd: " + cmd, 1
		}
	})

	// 1. Suggested roots on "" and "/".
	for _, root := range []string{"", "/"} {
		res, err := runner.Browse(context.Background(), root)
		if err != nil {
			t.Fatalf("Browse(%q): %v", root, err)
		}
		if len(res.Entries) != 5 || res.Entries[0].Path != "/var/tmp" || res.Entries[4].Path != "/" {
			t.Fatalf("Browse(%q) entries = %+v", root, res.Entries)
		}
	}

	// 2. Normal browse with df.
	res, err := runner.Browse(context.Background(), "/mnt")
	if err != nil {
		t.Fatalf("Browse(/mnt): %v", err)
	}
	if res.Parent != "/" || len(res.Entries) != 2 || res.Entries[0].Name != "backups" || res.Entries[1].Name != "iso" {
		t.Fatalf("unexpected browse result: %+v", res)
	}
	if res.FreeBytes == nil || *res.FreeBytes != 92160*1024 {
		t.Fatalf("FreeBytes = %v, want %d", res.FreeBytes, 92160*1024)
	}

	// 3. df failure omits free_bytes instead of failing.
	dfFail = true
	res, err = runner.Browse(context.Background(), "/mnt")
	if err != nil {
		t.Fatalf("Browse(/mnt) with df failure: %v", err)
	}
	if res.FreeBytes != nil {
		t.Fatalf("expected FreeBytes nil on df failure, got %d", *res.FreeBytes)
	}
	dfFail = false

	// 4. Upload + RemoteStatSize + RemoteFreeBytes.
	localFile := filepath.Join(t.TempDir(), "payload.tar.zst")
	payload := []byte("zstd-test-payload-0123456789abcdef")
	if err := os.WriteFile(localFile, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	remoteFile := filepath.Join(remoteDir, "vzdump-lxc-112-2026_12_09-17_30_00.tar.zst")
	if err := runner.Upload(context.Background(), localFile, remoteFile); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	gotBytes, err := os.ReadFile(remoteFile)
	if err != nil || string(gotBytes) != string(payload) {
		t.Fatalf("uploaded content mismatch: %q, err=%v", gotBytes, err)
	}
	sz, err := runner.RemoteStatSize(context.Background(), remoteFile)
	if err != nil || sz != int64(len(payload)) {
		t.Fatalf("RemoteStatSize = (%d, %v), want %d", sz, err, len(payload))
	}
	free, err := runner.RemoteFreeBytes(context.Background(), "/mnt/backups")
	if err != nil || free != 51200*1024 {
		t.Fatalf("RemoteFreeBytes = (%d, %v), want %d", free, err, 51200*1024)
	}

	// 5. NextVMID primary + fallback + VMIDExists.
	nextID, err := runner.NextVMID(context.Background())
	if err != nil || nextID != 112 {
		t.Fatalf("NextVMID = (%d, %v), want 112", nextID, err)
	}
	pveshFail = true
	nextID, err = runner.NextVMID(context.Background())
	if err != nil || nextID != 107 {
		t.Fatalf("NextVMID fallback = (%d, %v), want 107", nextID, err)
	}
	if exists, err := runner.VMIDExists(context.Background(), 105); err != nil || !exists {
		t.Fatalf("VMIDExists(105) = (%v, %v), want (true, nil)", exists, err)
	}
	if exists, err := runner.VMIDExists(context.Background(), 200); err != nil || exists {
		t.Fatalf("VMIDExists(200) = (%v, %v), want (false, nil)", exists, err)
	}

	// 6. Timeout propagates context.DeadlineExceeded.
	slowMode = true
	tctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = runner.Browse(tctx, "/mnt")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
}

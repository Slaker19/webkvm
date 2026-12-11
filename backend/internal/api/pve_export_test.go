package api

import (
	"archive/tar"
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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"webkvm/internal/audit"
	"webkvm/internal/backupstore"
	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/models"
	"webkvm/internal/nodes"
	"webkvm/internal/pve"
	"webkvm/internal/vzdump"
)

type pveExportFakeCompute struct {
	compute.Backend
	vms       map[string]models.VM
	snapshots map[string][]models.Snapshot
	starts    int
	stops     int
}

func (f *pveExportFakeCompute) GetDomain(id string) (models.VM, error) {
	if vm, ok := f.vms[id]; ok {
		return vm, nil
	}
	return models.VM{}, errors.New("instance not found")
}

func (f *pveExportFakeCompute) ListDomains() ([]models.VM, error) {
	out := make([]models.VM, 0, len(f.vms))
	for _, vm := range f.vms {
		out = append(out, vm)
	}
	return out, nil
}

func (f *pveExportFakeCompute) ListSnapshots(id string) ([]models.Snapshot, error) {
	return f.snapshots[id], nil
}

func (f *pveExportFakeCompute) StartDomain(id string) error {
	f.starts++
	return nil
}

func (f *pveExportFakeCompute) ShutdownDomain(id string) error {
	f.stops++
	return nil
}

func (f *pveExportFakeCompute) ForceOffDomain(id string) error {
	f.stops++
	return nil
}

func (f *pveExportFakeCompute) ExportDomain(_ context.Context, id string, _ compute.ExportBackupOptions, w io.Writer) (backupstore.ProducerResult, error) {
	vm, ok := f.vms[id]
	if !ok {
		return backupstore.ProducerResult{}, errors.New("instance not found")
	}
	tw := tar.NewWriter(w)
	backupYAML := fmt.Sprintf(`container:
  name: %s
  architecture: x86_64
  config:
    limits.cpu: "2"
    limits.memory: "512MB"
    security.privileged: %q
    security.nesting: %q
`, vm.Name, strconv.FormatBool(vm.Privileged), strconv.FormatBool(vm.Nesting))
	if err := writeTestTarFile(tw, "backup/backup.yaml", backupYAML); err != nil {
		return backupstore.ProducerResult{}, err
	}
	if err := writeTestTarFile(tw, "backup/container/rootfs/etc/hostname", vm.Name+"\n"); err != nil {
		return backupstore.ProducerResult{}, err
	}
	if err := tw.Close(); err != nil {
		return backupstore.ProducerResult{}, err
	}
	return backupstore.ProducerResult{DisksIncluded: 1}, nil
}

func writeTestTarFile(tw *tar.Writer, name, content string) error {
	hdr := &tar.Header{
		Name:     name,
		Mode:     0o644,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
		ModTime:  time.Now().UTC(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := io.WriteString(tw, content)
	return err
}

func startPVEExportFakeSSH(t *testing.T, dataDir string, execFn func(cmd, stdin string) (string, string, int)) (string, int) {
	t.Helper()
	sshDir := filepath.Join(dataDir, "cluster-ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	_, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pemBlock, err := ssh.MarshalPrivateKey(clientPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(sshDir, "id_ed25519")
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
			return nil, errors.New("unauthorized")
		},
	}
	cfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	knownHostsLine := knownhosts.Line([]string{net.JoinHostPort(host, portStr)}, hostSigner.PublicKey()) + "\n"
	if port == 22 {
		knownHostsLine = knownhosts.Line([]string{host}, hostSigner.PublicKey()) + "\n"
	}
	if err := os.WriteFile(filepath.Join(sshDir, "known_hosts"), []byte(knownHostsLine), 0o600); err != nil {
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
				for nc := range chans {
					if nc.ChannelType() != "session" {
						_ = nc.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, chReqs, err := nc.Accept()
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
								l := binary.BigEndian.Uint32(req.Payload[:4])
								if int(l)+4 > len(req.Payload) {
									_ = req.Reply(false, nil)
									return
								}
								cmd := string(req.Payload[4 : 4+l])
								_ = req.Reply(true, nil)
								var stdin string
								if cmd == "bash -s" {
									b, _ := io.ReadAll(ch)
									stdin = string(b)
								}
								out, errOut, code := execFn(cmd, stdin)
								if out != "" {
									_, _ = io.WriteString(ch, out)
								}
								if errOut != "" {
									_, _ = io.WriteString(ch.Stderr(), errOut)
								}
								_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
								return
							case "subsystem":
								if len(req.Payload) < 4 {
									_ = req.Reply(false, nil)
									return
								}
								l := binary.BigEndian.Uint32(req.Payload[:4])
								if int(l)+4 > len(req.Payload) {
									_ = req.Reply(false, nil)
									return
								}
								if string(req.Payload[4:4+l]) != "sftp" {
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

	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	return host, port
}

func newPVETestHandler(t *testing.T, dataDir string, comp compute.Backend) *Handler {
	t.Helper()
	al, err := audit.New(filepath.Join(dataDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = al.Close() })
	return &Handler{
		cfg:     &config.Config{DataDir: dataDir},
		compute: comp,
		sshKeys: nodes.NewSSHKeyStore(dataDir),
		audit:   al,
	}
}

func TestPVERoutesRequireAdminRole(t *testing.T) {
	for _, role := range []string{models.RoleViewer, models.RoleOperator} {
		r, token := liveRouter(t, "user-"+role, role, &models.UserPermissions{})
		for _, tc := range []struct {
			path, body string
		}{
			{"/api/pve/sources/pve1/browse", `{"path":""}`},
			{"/api/pve/export", `{"host":"pve1","guest":"ct1","dir":"/var/tmp"}`},
		} {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("role %s POST %s: status=%d, want 403 (body=%s)", role, tc.path, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestBrowsePVESource_HTTP(t *testing.T) {
	dataDir := t.TempDir()
	var slow bool
	host, sshPort := startPVEExportFakeSSH(t, dataDir, func(cmd, _ string) (string, string, int) {
		if slow {
			time.Sleep(250 * time.Millisecond)
		}
		switch cmd {
		case "LC_ALL=C ls -1Ap -- '/var/lib/vz'":
			return "template/\ndump/\nimages/\nprivate.txt\n", "", 0
		case "LC_ALL=C df -Pk -- '/var/lib/vz'":
			return "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/nvme0n1p1 100000 20000 80000 20% /var/lib/vz\n", "", 0
		default:
			return "", "ls: cannot access: No such file or directory", 2
		}
	})

	h := newPVETestHandler(t, dataDir, nil)
	if err := h.pveSources().Put(pve.Connection{
		Host: host, Port: 8006, SSHPort: sshPort, TokenID: "u@pve!t", TokenSecret: "sec",
	}); err != nil {
		t.Fatal(err)
	}

	mux := chi.NewRouter()
	mux.Post("/api/pve/sources/{host}/browse", h.BrowsePVESource)

	doBrowse := func(hName, body string, timeout time.Duration) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/pve/sources/"+hName+"/browse", strings.NewReader(body))
		if timeout > 0 {
			ctx, cancel := context.WithTimeout(req.Context(), timeout)
			defer cancel()
			req = req.WithContext(ctx)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Unknown source -> 404.
	if rec := doBrowse("missing-host", `{"path":""}`, 0); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown source status=%d, want 404", rec.Code)
	}

	// Invalid paths -> 400.
	for _, bad := range []string{`{"path":"../etc"}`, `{"path":"/proc"}`, `{"path":"relative"}`, `{"path":"/tmp\n"}`} {
		if rec := doBrowse(host, bad, 0); rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s status=%d, want 400", bad, rec.Code)
		}
	}

	// Empty path -> suggested roots.
	rec := doBrowse(host, `{"path":""}`, 0)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty browse status=%d: %s", rec.Code, rec.Body.String())
	}
	var rootResp pve.BrowseResult
	if err := json.Unmarshal(rec.Body.Bytes(), &rootResp); err != nil {
		t.Fatal(err)
	}
	if len(rootResp.Entries) != 5 {
		t.Fatalf("expected 5 suggested roots, got %+v", rootResp.Entries)
	}

	// Valid path -> sorted entries, parent, free_bytes.
	rec = doBrowse(host, `{"path":"/var/lib/vz"}`, 0)
	if rec.Code != http.StatusOK {
		t.Fatalf("browse /var/lib/vz status=%d: %s", rec.Code, rec.Body.String())
	}
	var dirResp pve.BrowseResult
	if err := json.Unmarshal(rec.Body.Bytes(), &dirResp); err != nil {
		t.Fatal(err)
	}
	if dirResp.Parent != "/var/lib" || len(dirResp.Entries) != 3 || dirResp.Entries[0].Name != "dump" {
		t.Fatalf("unexpected browse response: %+v", dirResp)
	}
	if dirResp.FreeBytes == nil || *dirResp.FreeBytes != 80000*1024 {
		t.Fatalf("unexpected free_bytes: %v", dirResp.FreeBytes)
	}

	// Remote command failure -> 502.
	if rec := doBrowse(host, `{"path":"/does-not-exist"}`, 0); rec.Code != http.StatusBadGateway {
		t.Fatalf("missing remote dir status=%d, want 502", rec.Code)
	}

	// Timeout -> 504.
	slow = true
	if rec := doBrowse(host, `{"path":"/var/lib/vz"}`, 40*time.Millisecond); rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("timeout status=%d, want 504 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestExportToPVE_HTTP(t *testing.T) {
	dataDir := t.TempDir()
	remoteBackupDir := t.TempDir()
	var dfAvailKB int64 = 500000 // ~500 MB

	host, sshPort := startPVEExportFakeSSH(t, dataDir, func(cmd, stdin string) (string, string, int) {
		switch {
		case cmd == "pvesh get /cluster/nextid --output-format json":
			return "120\n", "", 0
		case strings.HasPrefix(cmd, "LC_ALL=C df -Pk -- "):
			return fmt.Sprintf("Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 1000000 500000 %d 50%% %s\n", dfAvailKB, remoteBackupDir), "", 0
		case cmd == "bash -s" && strings.Contains(stdin, "pct status"):
			if strings.Contains(stdin, "pct status 105") {
				return "EXISTS\n", "", 0
			}
			return "FREE\n", "", 0
		default:
			return "", "unexpected cmd: " + cmd, 1
		}
	})

	comp := &pveExportFakeCompute{
		vms: map[string]models.VM{
			"webct": {
				ID: "webct", Name: "webct", Type: "container", Hypervisor: "incus",
				State: models.VMStateRunning, Privileged: true, Nesting: true,
			},
			"kvm1": {
				ID: "kvm1", Name: "kvm1", Type: "vm", Hypervisor: "kvm",
			},
		},
		snapshots: map[string][]models.Snapshot{
			"webct": {{ID: "snap0", Name: "snap0"}},
		},
	}

	h := newPVETestHandler(t, dataDir, comp)
	if err := h.pveSources().Put(pve.Connection{
		Host: host, Port: 8006, SSHPort: sshPort, TokenID: "u@pve!t", TokenSecret: "sec",
	}); err != nil {
		t.Fatal(err)
	}

	doExport := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/pve/export", strings.NewReader(body))
		req.Header.Set("X-User", "admin")
		req.Header.Set("X-Role", models.RoleAdmin)
		rec := httptest.NewRecorder()
		h.ExportToPVE(rec, req)
		return rec
	}

	// 1. Validation failures (400).
	for _, bad := range []string{
		`{"host":"","guest":"webct","dir":"/var/tmp"}`,
		`{"host":"` + host + `","guest":"","dir":"/var/tmp"}`,
		`{"host":"` + host + `","guest":"webct","dir":"relative"}`,
		`{"host":"` + host + `","guest":"webct","dir":"/proc"}`,
		`{"host":"` + host + `","guest":"webct","dir":"/var/tmp","vmid":-1}`,
		`{"host":"` + host + `","guest":"webct","dir":"/var/tmp","vmid":"abc"}`,
		`{"host":"` + host + `","guest":"kvm1","dir":"/var/tmp"}`,
	} {
		if rec := doExport(bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad export %s: status=%d, want 400 (body=%s)", bad, rec.Code, rec.Body.String())
		}
	}

	// 2. Unknown source / unknown guest -> 404.
	if rec := doExport(`{"host":"unknown","guest":"webct","dir":"` + remoteBackupDir + `"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown source status=%d, want 404", rec.Code)
	}
	if rec := doExport(`{"host":"` + host + `","guest":"no-such-ct","dir":"` + remoteBackupDir + `"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown guest status=%d, want 404", rec.Code)
	}

	// 3. Existing VMID -> 409 Conflict.
	if rec := doExport(fmt.Sprintf(`{"host":%q,"guest":"webct","dir":%q,"vmid":105}`, host, remoteBackupDir)); rec.Code != http.StatusConflict {
		t.Fatalf("existing vmid status=%d, want 409 (body=%s)", rec.Code, rec.Body.String())
	}

	// 4. Insufficient remote free space -> 409 Conflict.
	dfAvailKB = 0
	if rec := doExport(fmt.Sprintf(`{"host":%q,"guest":"webct","dir":%q,"vmid":0}`, host, remoteBackupDir)); rec.Code != http.StatusConflict {
		t.Fatalf("no space status=%d, want 409 (body=%s)", rec.Code, rec.Body.String())
	}
	dfAvailKB = 500000

	// 5. Happy path with vmid=0, auto-assigned 120, uploaded via SFTP, warnings, audit.
	rec := doExport(fmt.Sprintf(`{"host":%q,"guest":"webct","dir":%q,"vmid":0,"compress":true}`, host, remoteBackupDir))
	if rec.Code != http.StatusOK {
		t.Fatalf("happy export status=%d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var resp struct {
		Path     string   `json:"path"`
		Size     int64    `json:"size"`
		VMID     int      `json:"vmid"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.VMID != 120 {
		t.Fatalf("vmid=%d, want 120", resp.VMID)
	}
	if !strings.HasPrefix(filepath.Base(resp.Path), "vzdump-lxc-120-") || !strings.HasSuffix(resp.Path, ".tar.zst") {
		t.Fatalf("unexpected filename: %q", resp.Path)
	}
	fi, err := os.Stat(resp.Path)
	if err != nil || fi.Size() != resp.Size || resp.Size <= 0 {
		t.Fatalf("uploaded file stat=(%v, %v), resp.Size=%d", fi, err, resp.Size)
	}
	isVzdump, err := vzdump.IsVzdumpLXC(resp.Path)
	if err != nil || !isVzdump {
		t.Fatalf("IsVzdumpLXC(%q) = (%v, %v), want true", resp.Path, isVzdump, err)
	}
	joinedWarnings := strings.Join(resp.Warnings, " | ")
	for _, wantSub := range []string{"snap0", "privilegiado", "nesting"} {
		if !strings.Contains(joinedWarnings, wantSub) {
			t.Errorf("expected warning mentioning %q in %q", wantSub, joinedWarnings)
		}
	}
	if comp.starts != 0 || comp.stops != 0 {
		t.Fatalf("source container must not be started or stopped (starts=%d stops=%d)", comp.starts, comp.stops)
	}

	// Verify audit entry `pve.export`.
	_ = h.audit.Close()
	auditRaw, err := os.ReadFile(filepath.Join(dataDir, "audit.log"))
	if err != nil || !strings.Contains(string(auditRaw), `"action":"pve.export"`) {
		t.Fatalf("expected pve.export audit entry, got %q (err=%v)", string(auditRaw), err)
	}
}

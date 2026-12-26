package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/audit"
	"webkvm/internal/cloudinit"
	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/models"
)

func newTestHandlerWithSnippets(t *testing.T) (*Handler, string) {
	tmp := t.TempDir()
	store, err := cloudinit.NewSnippetStore(tmp)
	if err != nil {
		t.Fatal(err)
	}
	auditFile := tmp + "/audit.log"
	auditLogger, err := audit.New(auditFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{DataDir: tmp}
	h := &Handler{
		cfg:      cfg,
		snippets: store,
		audit:    auditLogger,
	}
	return h, tmp
}

func TestListCloudInitSnippets(t *testing.T) {
	h, _ := newTestHandlerWithSnippets(t)
	req := httptest.NewRequest(http.MethodGet, "/api/cloudinit/snippets", nil)
	w := httptest.NewRecorder()

	h.ListCloudInitSnippets(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var list []cloudinit.Snippet
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) < 4 {
		t.Errorf("expected at least 4 presets, got %d", len(list))
	}
}

func TestCloudInitSnippetsCRUD(t *testing.T) {
	h, _ := newTestHandlerWithSnippets(t)

	// Create
	payload := `{"name":"Nginx Web Server","description":"Installs nginx","type":"user-data","content":"#cloud-config\npackages:\n  - nginx\n"}`
	req := httptest.NewRequest(http.MethodPost, "/api/cloudinit/snippets", strings.NewReader(payload))
	w := httptest.NewRecorder()
	h.CreateCloudInitSnippet(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}

	var created cloudinit.Snippet
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Name != "Nginx Web Server" {
		t.Fatalf("invalid created snippet: %+v", created)
	}

	// Get
	r := chi.NewRouter()
	r.Get("/api/cloudinit/snippets/{id}", h.GetCloudInitSnippet)
	r.Put("/api/cloudinit/snippets/{id}", h.UpdateCloudInitSnippet)
	r.Delete("/api/cloudinit/snippets/{id}", h.DeleteCloudInitSnippet)

	reqGet := httptest.NewRequest(http.MethodGet, "/api/cloudinit/snippets/"+created.ID, nil)
	wGet := httptest.NewRecorder()
	r.ServeHTTP(wGet, reqGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("expected 200 on get, got %d", wGet.Code)
	}

	// Update
	upPayload := `{"name":"Nginx Web Server v2","content":"#cloud-config\npackages:\n  - nginx\n  - curl\n"}`
	reqUp := httptest.NewRequest(http.MethodPut, "/api/cloudinit/snippets/"+created.ID, strings.NewReader(upPayload))
	wUp := httptest.NewRecorder()
	r.ServeHTTP(wUp, reqUp)
	if wUp.Code != http.StatusOK {
		t.Fatalf("expected 200 on update, got %d: %s", wUp.Code, wUp.Body.String())
	}

	// Delete
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/cloudinit/snippets/"+created.ID, nil)
	wDel := httptest.NewRecorder()
	r.ServeHTTP(wDel, reqDel)
	if wDel.Code != http.StatusOK {
		t.Fatalf("expected 200 on delete, got %d: %s", wDel.Code, wDel.Body.String())
	}
}

func TestPreviewCloudInit(t *testing.T) {
	h, _ := newTestHandlerWithSnippets(t)

	body, _ := json.Marshal(PreviewCloudInitRequest{
		SnippetID: "preset-docker",
		User:      "devops",
		Hostname:  "docker-node-1",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/cloudinit/preview", bytes.NewReader(body))
	w := httptest.NewRecorder()

	h.PreviewCloudInit(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	ud := resp["user_data"]
	if !strings.Contains(ud, "name: devops") || !strings.Contains(ud, "docker-ce") || !strings.Contains(ud, "usermod -aG docker") {
		t.Errorf("preview user-data missing expected fields:\n%s", ud)
	}

	// A container without a user gives its password to root.
	body, _ = json.Marshal(PreviewCloudInitRequest{SnippetID: "preset-docker", Password: "secret1"})
	w = httptest.NewRecorder()
	h.PreviewCloudInit(w, httptest.NewRequest(http.MethodPost, "/api/cloudinit/preview", bytes.NewReader(body)))
	if !strings.Contains(w.Body.String(), "usermod -aG docker root") {
		t.Errorf("the snippet has no user:\n%s", w.Body.String())
	}
}

func TestCloudInitRejectsInvalidTemplates(t *testing.T) {
	h, _ := newTestHandlerWithSnippets(t)
	invalid := `{{ printf "%s" .VM.User }}`
	sn, err := h.snippets.Create(cloudinit.Snippet{Name: "invalid template", Content: invalid})
	if err != nil {
		t.Fatal(err)
	}
	large, err := h.snippets.Create(cloudinit.Snippet{Name: "large snippet", Content: strings.Repeat("x", cloudinit.MaxTemplateBytes/2)})
	if err != nil {
		t.Fatal(err)
	}
	large2, err := h.snippets.Create(cloudinit.Snippet{Name: "large snippet 2", Content: strings.Repeat("y", cloudinit.MaxTemplateBytes/2)})
	if err != nil {
		t.Fatal(err)
	}
	repeated := []string{large.ID, large2.ID} // joined source exceeds the limit by one byte
	for _, payload := range []PreviewCloudInitRequest{
		{CustomUserData: invalid},
		{SnippetID: sn.ID},
		{SnippetIDs: repeated},
	} {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/cloudinit/preview", bytes.NewReader(body))
		w := httptest.NewRecorder()
		h.PreviewCloudInit(w, req)
		if w.Code != http.StatusBadRequest || (!strings.Contains(w.Body.String(), "template expansion error") && !strings.Contains(w.Body.String(), "exceed")) {
			t.Fatalf("expected preview rejection, got %d: %.200s", w.Code, w.Body.String())
		}
	}
	for _, req := range []*models.CloudInitRequest{{SnippetID: sn.ID}, {SnippetIDs: repeated}} {
		if err := h.applyCloudInit("11111111-1111-1111-1111-111111111111", req); err == nil || !strings.Contains(err.Error(), "cloud-init") {
			t.Fatalf("expected create-time template rejection, got %v", err)
		}
		if path, err := h.buildCloudInitSeed("11111111-1111-1111-1111-111111111111", req, false, false); path != "" || err == nil || !strings.Contains(err.Error(), "cloud-init") {
			t.Fatalf("expected reapply template rejection, got %q, %v", path, err)
		}
	}
}

func TestPreviewCloudInitSudoPolicy(t *testing.T) {
	h, _ := newTestHandlerWithSnippets(t)
	for _, tt := range []struct {
		name string
		req  PreviewCloudInitRequest
		want string
	}{
		{name: "default", want: "ALL"},
		{name: "explicit opt-in", req: PreviewCloudInitRequest{SudoNoPassword: true}, want: "NOPASSWD:ALL"},
		{name: "Ansible preset", req: PreviewCloudInitRequest{SnippetID: "preset-ansible"}, want: "NOPASSWD:ALL"},
		{name: "Ansible in selection", req: PreviewCloudInitRequest{SnippetIDs: []string{"preset-ansible"}}, want: "NOPASSWD:ALL"},
		{name: "custom data goes with the preset", req: PreviewCloudInitRequest{SnippetID: "preset-ansible", CustomUserData: "#cloud-config\n"}, want: "NOPASSWD:ALL"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.req.User = "automation"
			body, err := json.Marshal(tt.req)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/cloudinit/preview", bytes.NewReader(body))
			w := httptest.NewRecorder()
			h.PreviewCloudInit(w, req)
			var resp map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || !strings.Contains(resp["user_data"], "    sudo: ALL=(ALL) "+tt.want+"\n") {
				t.Fatalf("preview status %d, want sudo rule %q", w.Code, tt.want)
			}
		})
	}
}

const seedTestVMID = "3c3850b4-4448-4d0c-ac13-c5147383995e"

func TestFindCloudInitCdrom(t *testing.T) {
	h, _ := newTestHandlerWithSnippets(t)
	disks := []models.DiskInfo{
		{Device: "cdrom", Target: "sda", Source: "/pool/isos/seed-previous-name.iso"},
		{Device: "disk", Target: "vda", Source: filepath.Join(h.cloudinitDir(), "seed-not-a-cdrom.iso")},
		{Device: "cdrom", Target: "sdb", Source: filepath.Join(h.cloudinitDir(), "seed-previous-name.iso")},
	}
	if cd := h.findCloudInitCdrom(disks); cd == nil || cd.Target != "sdb" {
		t.Fatalf("expected legacy seed in sdb, got %+v", cd)
	}
	if cd := h.findCloudInitCdrom(disks[:2]); cd != nil {
		t.Fatalf("ordinary media must not be selected: %+v", cd)
	}
}

func TestBuildCloudInitSeedUsesFreshISOAndInstanceID(t *testing.T) {
	if _, err := exec.LookPath("xorriso"); err != nil {
		t.Skip("xorriso not available in test environment")
	}
	h, _ := newTestHandlerWithSnippets(t)
	req := &models.CloudInitRequest{Hostname: "vm1"}
	var paths, metadata []string
	for range 2 {
		iso, err := h.buildCloudInitSeed(seedTestVMID, req, true, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(filepath.Base(iso), "vm-"+seedTestVMID+"-") {
			t.Fatalf("seed path is not scoped to VM UUID: %s", iso)
		}
		paths = append(paths, iso)
	}
	for _, iso := range paths {
		meta := filepath.Join(t.TempDir(), "meta-data")
		if out, err := exec.Command("xorriso", "-osirrox", "on", "-indev", iso, "-extract", "/meta-data", meta).CombinedOutput(); err != nil {
			t.Fatalf("extract metadata: %v: %s", err, out)
		}
		data, err := os.ReadFile(meta)
		if err != nil {
			t.Fatal(err)
		}
		metadata = append(metadata, string(data))
	}
	if paths[0] == paths[1] || metadata[0] == metadata[1] {
		t.Fatalf("reapply reuses path or instance ID: %v, %q", paths, metadata)
	}
}

type seedTestBackend struct {
	compute.Backend
	vm                                        models.VM
	meta                                      models.VMMeta
	attachErr                                 error
	attached                                  models.AttachDiskRequest
	updatedTarget, updatedSource, cleanupPath string
}

func (b *seedTestBackend) GetDomain(string) (models.VM, error)     { return b.vm, nil }
func (b *seedTestBackend) GetVMMeta(string) (models.VMMeta, error) { return b.meta, nil }
func (b *seedTestBackend) AttachDisk(_ string, req models.AttachDiskRequest) error {
	b.attached = req
	return b.attachErr
}

func (b *seedTestBackend) UpdateDiskSource(_, target, src string, _ bool) error {
	b.updatedTarget, b.updatedSource = target, src
	return b.attachErr
}

func (b *seedTestBackend) RemoveUnusedSeedISO(path string) (bool, error) {
	b.cleanupPath = path
	return false, nil // simulate a second VM or snapshot still referencing the seed
}

func TestReapplyCloudInitSwitchesRenamedVMFromSharedLegacySeed(t *testing.T) {
	h, legacy := newSeedTestHandler(t)
	b := &seedTestBackend{vm: models.VM{
		ID: seedTestVMID, Name: "current-name",
		Disks: []models.DiskInfo{{Device: "cdrom", Source: legacy, Target: "sdb"}},
	}}
	h.compute = b
	req := snippetRequest(http.MethodPost, "/", "alice", models.RoleOperator, models.CloudInitRequest{Hostname: "vm"}, seedTestVMID)
	w := httptest.NewRecorder()
	h.ReapplyCloudInit(w, req)
	if w.Code != http.StatusOK || b.updatedTarget != "sdb" || b.updatedSource == legacy || b.attached.Source != "" {
		t.Fatalf("expected swap in the existing slot, got %d: %s, backend %+v", w.Code, w.Body, b)
	}
	if b.cleanupPath != legacy {
		t.Fatalf("expected reference-checked cleanup of %q, got %q", legacy, b.cleanupPath)
	}
	if got, err := os.ReadFile(legacy); err != nil || string(got) != "original seed" {
		t.Fatalf("shared seed changed: %q, err=%v", got, err)
	}
	if got, err := os.ReadFile(b.updatedSource); err != nil || string(got) != "new seed" {
		t.Fatalf("replacement seed missing: %q, err=%v", got, err)
	}
}

// A new password for a VM with a fixed address must not leave it with DHCP.
func TestReapplyCloudInitNetwork(t *testing.T) {
	h, legacy := newSeedTestHandler(t)
	seed := []models.DiskInfo{{Device: "cdrom", Source: legacy, Target: "sdb"}}
	nets := []models.CloudInitNetworkConfig{{Interface: "eth0", IPv4: "192.0.2.5/24"}}
	for name, c := range map[string]struct {
		disks []models.DiskInfo
		user  string
		nets  []models.CloudInitNetworkConfig
		want  string
	}{
		"with a seed":           {disks: seed, want: "config: disabled"},
		"provisioned before":    {user: "webkvm", want: "config: disabled"},
		"never provisioned":     {want: "dhcp4: true"},
		"with a network of its": {disks: seed, nets: nets, want: "macaddress: '52:54:00:00:00:01'"},
	} {
		h.compute = &seedTestBackend{
			vm:   models.VM{ID: seedTestVMID, Name: "vm", Disks: c.disks, Networks: []models.NetIface{{MAC: "52:54:00:00:00:01"}}},
			meta: models.VMMeta{CiUser: c.user},
		}
		w := httptest.NewRecorder()
		h.ReapplyCloudInit(w, snippetRequest(http.MethodPost, "/", "alice", models.RoleOperator, models.CloudInitRequest{Hostname: "vm", Networks: c.nets}, seedTestVMID))
		got, err := os.ReadFile(os.Getenv("SEED_NETWORK"))
		if w.Code != http.StatusOK || err != nil || !strings.Contains(string(got), c.want) {
			t.Errorf("%s: %d %s, network-config %q (%v), want %q", name, w.Code, w.Body, got, err, c.want)
		}
	}
}

func TestReapplyCloudInitDoesNotTouchUnattachedLegacySeed(t *testing.T) {
	h, legacy := newSeedTestHandler(t)
	b := &seedTestBackend{vm: models.VM{ID: seedTestVMID, Name: "previous-name"}}
	h.compute = b

	req := snippetRequest(http.MethodPost, "/", "alice", models.RoleOperator, models.CloudInitRequest{Hostname: "vm"}, seedTestVMID)
	w := httptest.NewRecorder()
	h.ReapplyCloudInit(w, req)
	if w.Code != http.StatusOK || b.attached.Source == "" || b.attached.Source == legacy || b.cleanupPath != "" {
		t.Fatalf("expected a separate seed attachment, got %d: %s, backend %+v", w.Code, w.Body, b)
	}
	if got, err := os.ReadFile(legacy); err != nil || string(got) != "original seed" {
		t.Fatalf("unattached legacy seed changed: %q, err=%v", got, err)
	}
}

func TestApplyCloudInitPreservesLegacySeedAndKeepsNewSeedAfterAttachFailure(t *testing.T) {
	h, legacy := newSeedTestHandler(t)
	attachErr := errors.New("attach failed")
	b := &seedTestBackend{attachErr: attachErr}
	h.compute = b
	if err := h.applyCloudInit(seedTestVMID, &models.CloudInitRequest{Hostname: "vm"}); !errors.Is(err, attachErr) {
		t.Fatalf("got %v, want attach error", err)
	}
	if got, err := os.ReadFile(legacy); err != nil || string(got) != "original seed" {
		t.Fatalf("legacy seed changed: %q, err=%v", got, err)
	}
	if got, err := os.ReadFile(b.attached.Source); err != nil || string(got) != "new seed" {
		t.Fatalf("seed for defined VM missing: %q, err=%v", got, err)
	}
	if entries, err := os.ReadDir(h.cloudinitDir()); err != nil || len(entries) != 2 {
		t.Fatalf("staging artifacts left behind: %v, err=%v", entries, err)
	}
}

func newSeedTestHandler(t *testing.T) (*Handler, string) {
	t.Helper()
	binDir := t.TempDir()
	isoWriter := `#!/bin/sh
while [ "$1" != "-output" ] && [ "$#" -gt 0 ]; do shift; done
printf 'new seed' > "$2"
while [ "$#" -gt 1 ]; do shift; done
while read -r line; do echo "$line"; done < "$1/network-config" > "$SEED_NETWORK"
`
	if err := os.WriteFile(filepath.Join(binDir, "xorriso"), []byte(isoWriter), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("SEED_NETWORK", filepath.Join(binDir, "network-config"))
	h := &Handler{cfg: &config.Config{DataDir: t.TempDir()}}
	if err := os.MkdirAll(h.cloudinitDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(h.cloudinitDir(), "seed-previous-name.iso")
	if err := os.WriteFile(legacy, []byte("original seed"), 0o600); err != nil {
		t.Fatal(err)
	}
	return h, legacy
}

func TestPreviewCloudInitSnippetLimits(t *testing.T) {
	h, _ := newTestHandlerWithSnippets(t)
	add := func(id, content string) {
		t.Helper()
		if _, err := h.snippets.Create(cloudinit.Snippet{ID: id, Name: id, Content: content}); err != nil {
			t.Fatal(err)
		}
	}
	// Exactly 1 MiB with the separator. The third snippet pushes the
	// composition over budget even though each individual snippet fits.
	first := "#cloud-config\n# " + strings.Repeat("x", (1<<20)-len("#cloud-config\n# ")-3)
	add("first", first)
	add("second", "#y")
	add("third", "#z")
	repeated := make([]string, 33)
	for i := range repeated {
		repeated[i] = "first"
	}
	for _, tc := range []struct {
		name string
		ids  []string
		code int
		want string
	}{
		{"exact budget and duplicates", append(append([]string{}, repeated[:31]...), "second"), http.StatusOK, first + "\n#y"},
		{"too many references", repeated, http.StatusBadRequest, "at most 32"},
		{"distinct snippets exceed budget", []string{"first", "second", "third"}, http.StatusBadRequest, "exceed 1048576 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := snippetRequest(http.MethodPost, "/api/cloudinit/preview", "viewer", models.RoleViewer, PreviewCloudInitRequest{SnippetIDs: tc.ids}, "")
			limitRequestBody(http.HandlerFunc(h.PreviewCloudInit)).ServeHTTP(rec, req)
			if rec.Code != tc.code {
				t.Fatalf("status = %d, want %d", rec.Code, tc.code)
			}
			if tc.code != http.StatusOK {
				if !strings.Contains(rec.Body.String(), tc.want) {
					t.Fatalf("unexpected response: %s", rec.Body)
				}
				return
			}
			var resp map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp["expanded"] != tc.want {
				t.Fatalf("unexpected composition, got %d bytes, want %d", len(resp["expanded"]), len(tc.want))
			}
		})
	}
}

func TestCloudInitSeedRejectsOversizeComposition(t *testing.T) {
	h, _ := newTestHandlerWithSnippets(t)
	for _, id := range []string{"first", "second"} {
		if _, err := h.snippets.Create(cloudinit.Snippet{ID: id, Name: id, Content: strings.Repeat("x", 1<<19)}); err != nil {
			t.Fatal(err)
		}
	}
	// Only the newline puts these two snippets over the cap.
	req := &models.CloudInitRequest{User: "alice", SnippetIDs: []string{"first", "second"}}
	iso, err := h.buildCloudInitSeed("11111111-1111-1111-1111-111111111111", req, false, false)
	if iso != "" || err == nil || !strings.Contains(err.Error(), "exceed 1048576 bytes") {
		t.Fatalf("reapply seed: path = %q, error = %v", iso, err)
	}
	if err := h.applyCloudInit("11111111-1111-1111-1111-111111111111", req); err == nil || !strings.Contains(err.Error(), "exceed 1048576 bytes") {
		t.Fatalf("initial seed: error = %v", err)
	}
	if _, err := os.Stat(h.cloudinitDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("seed directory should not have been created: %v", err)
	}
}

// Containers get their configuration straight from the request, so the text of
// the snippets has to be in it.
func TestResolveUserDataFillsInSnippets(t *testing.T) {
	h, _ := newTestHandlerWithSnippets(t)
	req := models.CloudInitRequest{
		User: "ana", Password: "secret1", SnippetIDs: []string{"preset-docker", "preset-ansible"},
		CustomUserData: "#cloud-config\nruncmd:\n  - chown {{ .VM.User }} /srv\n",
	}
	if err := h.checkCloudInit(req); err != nil || req.SnippetData != nil {
		t.Fatalf("check: %v, %d documents in the request", err, len(req.SnippetData))
	}
	if err := h.resolveUserData(&req); err != nil {
		t.Fatal(err)
	}
	doc := cloudinit.BuildUserData(cloudinit.FromRequest(&req))
	for _, want := range []string{"usermod -aG docker ana", "chown ana /srv", "python3"} {
		if !strings.Contains(doc, want) {
			t.Errorf("no %q in\n%s", want, doc)
		}
	}
	if n := strings.Count(doc, "\nruncmd:"); n != 1 {
		t.Errorf("%d runcmd keys\n%s", n, doc)
	}

	req = models.CloudInitRequest{User: "ana", Password: "secret1", CustomUserData: "#cloud-config\nruncmd:\n  - docker ps --format '{{.Names}}'\n"}
	if err := h.resolveUserData(&req); err != nil || len(req.SnippetData) != 1 || !strings.Contains(req.SnippetData[0], "{{.Names}}") {
		t.Errorf("braces that are not ours: %v, %q", err, req.SnippetData)
	}
	if err := h.checkCloudInit(models.CloudInitRequest{CustomUserData: "#cloud-config\nruncmd: [ls]\n"}); err != nil {
		t.Errorf("only a document of the operator: %v", err)
	}
	req.CustomUserData = "#cloud-config\nruncmd: ["
	if err := h.checkCloudInit(req); err == nil {
		t.Error("a broken document must be refused before creating the VM")
	}
}

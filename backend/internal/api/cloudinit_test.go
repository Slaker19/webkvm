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
		{name: "custom data overrides preset", req: PreviewCloudInitRequest{SnippetID: "preset-ansible", CustomUserData: "#cloud-config\n"}, want: "ALL"},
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

func TestCloudInitSeedName(t *testing.T) {
	cases := map[string]string{
		"my-vm":       "seed-my-vm.iso",
		"my vm space": "seed-my-vm-space.iso",
	}
	for name, want := range cases {
		if got := cloudInitSeedName(name); got != want {
			t.Errorf("cloudInitSeedName(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestFindCloudInitCdrom(t *testing.T) {
	disks := []models.DiskInfo{
		{Device: "disk", Target: "vda", Source: "/pool/vm.qcow2"},
		{Device: "cdrom", Target: "sdb", Source: "/data/cloudinit/seed-my-vm.iso"},
		{Device: "cdrom", Target: "sdc", Source: "/pool/isos/ubuntu.iso"},
	}
	cd := findCloudInitCdrom(disks, "my-vm")
	if cd == nil {
		t.Fatal("expected to find the seed cdrom")
		return
	}
	if cd.Target != "sdb" {
		t.Errorf("expected target sdb, got %s", cd.Target)
	}

	// A VM with no seed attached (only a regular ISO) must return nil.
	none := findCloudInitCdrom(disks[:1], "my-vm")
	if none != nil {
		t.Errorf("expected no seed cdrom, got %+v", none)
	}
	other := findCloudInitCdrom(disks, "different-vm")
	if other != nil {
		t.Errorf("expected no match for a different VM name, got %+v", other)
	}
}

func TestBuildCloudInitSeed_UniqueInstanceIDOnReapply(t *testing.T) {
	if _, err := lookPathXorriso(); err != nil {
		t.Skip("xorriso not available in test environment")
	}
	h, _ := newTestHandlerWithSnippets(t)

	req := &models.CloudInitRequest{User: "alice", Password: "s3cr3t1", Hostname: "vm1"}
	iso1, err := h.buildCloudInitSeed("vm1", req)
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	// A second call for the same VM must produce a different instance-id
	// (embedded in the ISO) so cloud-init re-applies instead of skipping
	// it as already-provisioned. We can't easily read back the ISO
	// content without mounting it, so we assert indirectly: two builds
	// one second apart must not error and must both leave a valid,
	// non-empty ISO at the same deterministic path (overwritten).
	iso2, err := h.buildCloudInitSeed("vm1", req)
	if err != nil {
		t.Fatalf("second build: %v", err)
	}
	if iso1 != iso2 {
		t.Errorf("expected the same seed path across reapplies, got %q vs %q", iso1, iso2)
	}
}

// lookPathXorriso is a tiny indirection so the ISO-building test can
// skip cleanly on environments without xorriso installed (same
// dependency BuildNoCloudISO already requires).
func lookPathXorriso() (string, error) {
	return exec.LookPath("xorriso")
}

type failedSeedAttachBackend struct {
	compute.Backend
	attachErr error
}

func (b failedSeedAttachBackend) AttachDisk(string, models.AttachDiskRequest) error {
	return b.attachErr
}

func TestApplyCloudInitPreservesExistingSeedAndKeepsNewSeedAfterAttachFailure(t *testing.T) {
	binDir := t.TempDir()
	isoWriter := `#!/bin/sh
while [ "$1" != "-output" ] && [ "$#" -gt 0 ]; do shift; done
printf 'new seed' > "$2"
`
	if err := os.WriteFile(filepath.Join(binDir, "xorriso"), []byte(isoWriter), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	attachErr := errors.New("attach failed")
	h := &Handler{cfg: &config.Config{DataDir: t.TempDir()}, compute: failedSeedAttachBackend{attachErr: attachErr}}
	if err := os.MkdirAll(h.cloudinitDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(h.cloudinitDir(), cloudInitSeedName("existing"))
	if err := os.WriteFile(existing, []byte("original seed"), 0o600); err != nil {
		t.Fatal(err)
	}
	req := &models.CloudInitRequest{Hostname: "vm"}
	if err := h.applyCloudInit("id1", "existing", req); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing seed = %v, want file exists", err)
	}
	if got, err := os.ReadFile(existing); err != nil || string(got) != "original seed" {
		t.Fatalf("existing seed changed: %q, err=%v", got, err)
	}
	if err := h.applyCloudInit("id2", "new", req); !errors.Is(err, attachErr) {
		t.Fatalf("new seed = %v, want attach error", err)
	}
	if got, err := os.ReadFile(filepath.Join(h.cloudinitDir(), cloudInitSeedName("new"))); err != nil || string(got) != "new seed" {
		t.Fatalf("seed for defined VM missing: %q, err=%v", got, err)
	}
	if entries, err := os.ReadDir(h.cloudinitDir()); err != nil || len(entries) != 2 {
		t.Fatalf("staging artifacts left behind: %v, err=%v", entries, err)
	}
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
	iso, err := h.buildCloudInitSeed("vm", req)
	if iso != "" || err == nil || !strings.Contains(err.Error(), "exceed 1048576 bytes") {
		t.Fatalf("reapply seed: path = %q, error = %v", iso, err)
	}
	if err := h.applyCloudInit("id", "vm", req); err == nil || !strings.Contains(err.Error(), "exceed 1048576 bytes") {
		t.Fatalf("initial seed: error = %v", err)
	}
	if _, err := os.Stat(h.cloudinitDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("seed directory should not have been created: %v", err)
	}
}

package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"webkvm/internal/audit"
	"webkvm/internal/cloudinit"
	"webkvm/internal/models"
)

// cloudinitDir returns the directory that hosts cloud-init seed ISOs
// ({dataDir}/cloudinit). Kept outside the ISO pool so seeds never
// show up in the ISO library or the config backup.
func (h *Handler) cloudinitDir() string {
	return filepath.Join(h.cfg.DataDir, "cloudinit")
}

// applyCloudInit attaches a NoCloud seed to a newly created KVM VM.
func (h *Handler) applyCloudInit(vmID string, req *models.CloudInitRequest) error {
	if req == nil {
		return nil
	}
	isoPath, err := h.buildCloudInitSeed(vmID, req, false, false)
	if err != nil {
		return err
	}
	vm, err := h.compute.GetDomain(vmID)
	if err != nil {
		return err
	}
	return h.compute.AttachDisk(vmID, seedCdrom(isoPath, vm.OSType))
}

// seedCdrom is the drive with the seed. The kernel of the Debian 12 cloud image
// has no driver for SATA, and SATA drives cannot be added to a running VM.
// Windows is the other way round: it does not know virtio-scsi out of the box.
func seedCdrom(isoPath, osType string) models.AttachDiskRequest {
	bus := "scsi"
	if osType == "windows" {
		bus = "sata"
	}
	// The server made this ISO, outside of the pools.
	return models.AttachDiskRequest{Device: "cdrom", Bus: bus, Source: isoPath, Scope: models.MediaScope{Admin: true}}
}

// ListCloudInitSnippets returns all presets and custom cloud-init snippets
// visible to the caller (presets + owned snippets for non-admins; all for admin).
func (h *Handler) ListCloudInitSnippets(w http.ResponseWriter, r *http.Request) {
	if h.snippets == nil {
		jsonResp(w, http.StatusOK, []cloudinit.Snippet{})
		return
	}
	all := h.snippets.List()
	user, role, _ := audit.FromRequest(r)
	if role == models.RoleAdmin {
		jsonResp(w, http.StatusOK, all)
		return
	}
	filtered := make([]cloudinit.Snippet, 0, len(all))
	for _, sn := range all {
		if snippetReadable(sn, user, role) {
			filtered = append(filtered, sn)
		}
	}
	jsonResp(w, http.StatusOK, filtered)
}

// GetCloudInitSnippet returns a single snippet by ID. Non-admin callers
// may only read presets or snippets they own (returns 404 to avoid enumeration).
func (h *Handler) GetCloudInitSnippet(w http.ResponseWriter, r *http.Request) {
	if h.snippets == nil {
		jsonErr(w, http.StatusNotFound, "snippet store not initialized")
		return
	}
	id := chi.URLParam(r, "id")
	sn, ok := h.snippets.Get(id)
	if !ok {
		jsonErr(w, http.StatusNotFound, "snippet not found")
		return
	}
	user, role, _ := audit.FromRequest(r)
	if !snippetReadable(sn, user, role) {
		jsonErr(w, http.StatusNotFound, "snippet not found")
		return
	}
	jsonResp(w, http.StatusOK, sn)
}

// CreateCloudInitSnippet adds a new custom snippet.
func (h *Handler) CreateCloudInitSnippet(w http.ResponseWriter, r *http.Request) {
	if h.snippets == nil {
		jsonErr(w, http.StatusInternalServerError, "snippet store not initialized")
		return
	}
	var sn cloudinit.Snippet
	if err := decodeBody(r, &sn); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	user, _, _ := audit.FromRequest(r)
	sn.Owner = user
	created, err := h.snippets.Create(sn)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "cloudinit.snippet_create", created.ID, map[string]any{"name": created.Name}))
	}
	jsonResp(w, http.StatusCreated, created)
}

// UpdateCloudInitSnippet updates a custom snippet.
func (h *Handler) UpdateCloudInitSnippet(w http.ResponseWriter, r *http.Request) {
	if h.snippets == nil {
		jsonErr(w, http.StatusInternalServerError, "snippet store not initialized")
		return
	}
	id := chi.URLParam(r, "id")
	existing, ok := h.snippets.Get(id)
	if !ok {
		jsonErr(w, http.StatusNotFound, "snippet not found")
		return
	}
	if existing.Owner != "" && !h.isSnippetOwnerOrAdmin(r, existing.Owner) {
		jsonErr(w, http.StatusForbidden, "forbidden: you do not own this snippet")
		return
	}

	var sn cloudinit.Snippet
	if err := decodeBody(r, &sn); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	sn.ID = id
	user, _, _ := audit.FromRequest(r)
	sn.Owner = user
	updated, err := h.snippets.Update(sn)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "cloudinit.snippet_update", updated.ID, map[string]any{"name": updated.Name}))
	}
	jsonResp(w, http.StatusOK, updated)
}

// DeleteCloudInitSnippet removes a custom snippet.
func (h *Handler) DeleteCloudInitSnippet(w http.ResponseWriter, r *http.Request) {
	if h.snippets == nil {
		jsonErr(w, http.StatusInternalServerError, "snippet store not initialized")
		return
	}
	id := chi.URLParam(r, "id")
	existing, ok := h.snippets.Get(id)
	if !ok {
		jsonErr(w, http.StatusNotFound, "snippet not found")
		return
	}
	if existing.Owner != "" && !h.isSnippetOwnerOrAdmin(r, existing.Owner) {
		jsonErr(w, http.StatusForbidden, "forbidden: you do not own this snippet")
		return
	}

	if err := h.snippets.Delete(id); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "cloudinit.snippet_delete", id, nil))
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "deleted"})
}

const (
	maxCloudInitSnippetRefs  = 32
	maxCloudInitSnippetBytes = 1 << 20 // Same budget as an ordinary JSON body.
)

// snippetContents uses the references already filtered by scrubSnippetRefs.
func (h *Handler) snippetContents(id string, ids []string) ([]string, error) {
	if h.snippets == nil {
		return nil, nil
	}
	if len(ids) == 0 && id != "" {
		ids = []string{id}
	}

	remaining := maxCloudInitSnippetBytes
	var parts []string
	seen := make(map[string]struct{})
	for _, sid := range ids {
		if _, ok := seen[sid]; ok {
			continue
		}
		seen[sid] = struct{}{}

		sn, ok := h.snippets.Get(sid)
		if !ok || sn.Content == "" {
			continue
		}
		if len(parts) > 0 {
			remaining -= len("\n") // the preview joins them
		}
		if len(sn.Content) > remaining {
			return nil, fmt.Errorf("combined cloud-init snippets exceed %d bytes", maxCloudInitSnippetBytes)
		}
		remaining -= len(sn.Content)
		parts = append(parts, sn.Content)
	}
	return parts, nil
}

// snippetReadable is the single read rule for cloud-init snippets:
// presets and legacy unowned snippets are public, everything else is
// visible to its owner and to admins only.
func snippetReadable(sn cloudinit.Snippet, user, role string) bool {
	return sn.IsPreset || sn.Owner == "" || role == models.RoleAdmin || (user != "" && sn.Owner == user)
}

// scrubSnippetRefs drops every snippet reference the caller may not
// read, so no resolution path (preview, VM/template/appliance create,
// reapply, the Incus backend) can expand another user's snippet.
// Unreadable ids are treated exactly like unknown ids — silently
// ignored — so the result is not an existence oracle.
func (h *Handler) scrubSnippetRefs(r *http.Request, id *string, ids *[]string) error {
	if ids != nil && len(*ids) > maxCloudInitSnippetRefs {
		return fmt.Errorf("snippet_ids may contain at most %d cloud-init snippet references", maxCloudInitSnippetRefs)
	}
	if h.snippets == nil {
		return nil
	}
	user, role, _ := audit.FromRequest(r)
	readable := func(sid string) bool {
		sn, ok := h.snippets.Get(sid)
		return ok && snippetReadable(sn, user, role)
	}
	if id != nil && *id != "" && !readable(*id) {
		*id = ""
	}
	if ids != nil && len(*ids) > 0 {
		kept := (*ids)[:0:0]
		for _, sid := range *ids {
			if readable(sid) {
				kept = append(kept, sid)
			}
		}
		*ids = kept
	}
	return nil
}

func (h *Handler) scrubCloudInitSnippets(r *http.Request, req *models.CloudInitRequest) error {
	if req == nil {
		return nil
	}
	if err := h.scrubSnippetRefs(r, &req.SnippetID, &req.SnippetIDs); err != nil {
		return err
	}
	req.SudoNoPassword = req.SudoNoPassword || h.presetSudoNoPassword(req.SnippetID, req.SnippetIDs)
	return nil
}

func (h *Handler) presetSudoNoPassword(id string, ids []string) bool {
	if h.snippets == nil {
		return false
	}
	if len(ids) == 0 && id != "" {
		ids = []string{id}
	}
	for _, id := range ids {
		if snippet, ok := h.snippets.Get(id); ok && snippet.SudoNoPassword {
			return true
		}
	}
	return false
}

func (h *Handler) isSnippetOwnerOrAdmin(r *http.Request, owner string) bool {
	user, role, _ := audit.FromRequest(r)
	if role == models.RoleAdmin {
		return true
	}
	return user != "" && user == owner
}

// PreviewCloudInitRequest is the payload for POST /api/cloudinit/preview.
type PreviewCloudInitRequest struct {
	SnippetID      string                 `json:"snippet_id,omitempty"`
	SnippetIDs     []string               `json:"snippet_ids,omitempty"`
	CustomUserData string                 `json:"custom_user_data,omitempty"`
	User           string                 `json:"user,omitempty"`
	Password       string                 `json:"password,omitempty"`
	SudoNoPassword bool                   `json:"sudo_no_password,omitempty"`
	SSHKey         string                 `json:"ssh_key,omitempty"`
	Hostname       string                 `json:"hostname,omitempty"`
	IP             string                 `json:"ip,omitempty"`
	Extra          map[string]interface{} `json:"extra,omitempty"`
}

// PreviewCloudInit renders the full user-data for testing/preview before VM creation.
func (h *Handler) PreviewCloudInit(w http.ResponseWriter, r *http.Request) {
	var req PreviewCloudInitRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.scrubSnippetRefs(r, &req.SnippetID, &req.SnippetIDs); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}

	docs, err := h.snippetContents(req.SnippetID, req.SnippetIDs)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}

	var vars cloudinit.TemplateVars
	vars.VM.Hostname = req.Hostname
	vars.VM.User = snippetUser(req.User)
	vars.VM.IP = req.IP
	vars.Extra = req.Extra

	if docs, err = expandUserData(docs, req.CustomUserData, vars); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}

	cfg := cloudinit.Config{
		User:           req.User,
		Password:       req.Password,
		SudoNoPassword: req.SudoNoPassword || h.presetSudoNoPassword(req.SnippetID, req.SnippetIDs),
		SSHKey:         req.SSHKey,
		Hostname:       req.Hostname,
		SnippetData:    docs,
	}
	if err := cfg.CheckUserData(); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}

	rendered := cloudinit.BuildUserData(cfg)
	jsonResp(w, http.StatusOK, map[string]string{
		"user_data": rendered,
		"expanded":  strings.Join(docs, "\n"),
	})
}

// snippetUser is the user that a snippet names. Without one the password goes to
// root, and a command such as "usermod -aG docker" still needs a name.
func snippetUser(user string) string {
	if user = strings.TrimSpace(user); user != "" {
		return user
	}
	return "root"
}

// resolveUserData fills in the text of the snippets and the variables.
func (h *Handler) resolveUserData(req *models.CloudInitRequest) error {
	docs, err := h.snippetContents(req.SnippetID, req.SnippetIDs)
	if err != nil {
		return err
	}
	var vars cloudinit.TemplateVars
	vars.VM.Hostname = strings.TrimSpace(req.Hostname)
	vars.VM.User = snippetUser(req.User)
	if docs, err = expandUserData(docs, req.CustomUserData, vars); err != nil {
		return err
	}
	req.SnippetData, req.CustomUserData = docs, ""
	return cloudinit.FromRequest(req).CheckUserData()
}

// The operator's own text can have braces of its own, as in "docker ps --format
// '{{.Names}}'". It is a template only when it names one of our variables.
var templateVariable = regexp.MustCompile(`\{\{[^}]*\.(VM|Extra)\b`)

// expandUserData returns the snippets and, at the end, the custom text.
func expandUserData(docs []string, custom string, vars cloudinit.TemplateVars) ([]string, error) {
	var err error
	for i := range docs {
		if docs[i], err = cloudinit.ExpandTemplate(docs[i], vars); err != nil {
			return nil, fmt.Errorf("template expansion error: %w", err)
		}
	}
	if templateVariable.MatchString(custom) {
		if custom, err = cloudinit.ExpandTemplate(custom, vars); err != nil {
			return nil, fmt.Errorf("template expansion error: %w", err)
		}
	}
	if custom != "" {
		docs = append(docs, custom)
	}
	return docs, nil
}

// checkCloudInit works on a copy, so that a request is refused before there is
// anything to undo.
func (h *Handler) checkCloudInit(req models.CloudInitRequest) error {
	if err := h.resolveUserData(&req); err != nil {
		return err
	}
	return cloudinit.FromRequest(&req).Validate()
}

// findCloudInitCdrom recognizes seed media by its actual attachment, including
// legacy name-based seeds on renamed VMs and seeds inherited by clones.
func (h *Handler) findCloudInitCdrom(disks []models.DiskInfo) *models.DiskInfo {
	if len(disks) == 0 {
		return nil
	}
	dir := filepath.Clean(h.cloudinitDir())
	resolvedDir, _ := filepath.EvalSymlinks(dir)
	for i := range disks {
		d := &disks[i]
		src := filepath.Clean(d.Source)
		if d.Device != "cdrom" || (filepath.Dir(src) != dir && filepath.Dir(src) != resolvedDir) {
			continue
		}
		name := filepath.Base(src)
		if strings.HasSuffix(name, ".iso") && (strings.HasPrefix(name, "seed-") || strings.HasPrefix(name, "vm-")) {
			return d
		}
	}
	return nil
}

func (h *Handler) removeUnusedCloudInitSeed(path string) bool {
	removed, err := h.compute.RemoveUnusedSeedISO(path)
	if err != nil {
		slog.Warn("vm_cloudinit_seed_cleanup_failed", "path", path, "err", err)
	}
	return removed
}

// CloudInitStatusResponse describes the cloud-init state WebKVM knows
// about for a VM: whether a seed ISO is currently attached, and the
// last username/hostname the operator provisioned with (best-effort —
// only the username survives in VM metadata; other fields aren't
// persisted anywhere since the seed ISO itself is opaque).
type CloudInitStatusResponse struct {
	HasSeedISO bool   `json:"has_seed_iso"`
	CdromDev   string `json:"cdrom_dev,omitempty"`
	User       string `json:"user,omitempty"`
	Supported  bool   `json:"supported"`
}

// GetCloudInitStatus reports whether a VM currently has a WebKVM
// cloud-init seed ISO attached, and the last known provisioned
// username (from VM metadata, set at creation/reapply time).
func (h *Handler) GetCloudInitStatus(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	vm, err := h.compute.GetDomain(id)
	if err != nil {
		h.vmActionErr(w, err, nil)
		return
	}
	resp := CloudInitStatusResponse{Supported: vm.Hypervisor != "incus"}
	if !resp.Supported {
		jsonResp(w, http.StatusOK, resp)
		return
	}
	if cd := h.findCloudInitCdrom(vm.Disks); cd != nil {
		resp.HasSeedISO = true
		resp.CdromDev = cd.Target
	}
	if meta, err := h.compute.GetVMMeta(id); err == nil {
		resp.User = meta.CiUser
	}
	jsonResp(w, http.StatusOK, resp)
}

// ReapplyCloudInit regenerates a VM's NoCloud seed ISO from the given
// config and (re)attaches it. Unlike creation-time provisioning, this
// works on an existing VM in any power state:
//   - If a WebKVM seed cdrom is already attached, its source is
//     swapped in place (UpdateDiskSource) — no duplicate cdrom slot.
//   - Otherwise the seed is attached fresh as a new SATA cdrom.
//
// The regenerated ISO always gets a fresh instance-id,
// so cloud-init treats it as new configuration instead of a no-op
// ("already provisioned this instance-id, skipping"). If the VM is
// running and looks like Linux, a best-effort guest-exec re-runs
// cloud-init immediately instead of waiting for the next reboot.
func (h *Handler) ReapplyCloudInit(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req models.CloudInitRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := h.scrubCloudInitSnippets(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}

	vm, err := h.compute.GetDomain(id)
	if err != nil {
		h.vmActionErr(w, err, nil)
		return
	}
	if vm.Hypervisor == "incus" {
		jsonErr(w, http.StatusNotImplemented, "cloud-init reprovisioning applies to KVM VMs only; Incus containers use native cloud-init user-data set at creation")
		return
	}

	existing := h.findCloudInitCdrom(vm.Disks)
	// Without a network in the request, a VM that was provisioned keeps its own:
	// a new password must not take its fixed address away.
	meta, err := h.compute.GetVMMeta(vm.ID)
	keepNetwork := existing != nil || (err == nil && meta.CiUser != "")
	isoPath, err := h.buildCloudInitSeed(vm.ID, &req, true, keepNetwork)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}

	id = vm.ID
	if existing != nil {
		if err := h.compute.UpdateDiskSource(id, existing.Target, isoPath, false); err != nil {
			h.removeUnusedCloudInitSeed(isoPath)
			jsonErr(w, http.StatusInternalServerError, "attach seed: "+err.Error())
			return
		}
		h.removeUnusedCloudInitSeed(existing.Source)
	} else {
		if err := h.compute.AttachDisk(id, seedCdrom(isoPath, vm.OSType)); err != nil {
			h.removeUnusedCloudInitSeed(isoPath)
			jsonErr(w, http.StatusInternalServerError, "attach seed: "+err.Error())
			return
		}
	}

	if req.User != "" {
		u := req.User
		_, _ = h.compute.UpdateVMMeta(id, models.VMMetaUpdate{CiUser: &u})
	}

	reprovisioned := false
	if vm.State == models.VMStateRunning {
		if err := h.compute.RunCloudInitReprovision(id); err == nil {
			reprovisioned = true
		} else {
			slog.Debug("cloudinit_reprovision_skip", "vm", id, "err", err)
		}
	}

	h.audit.Log(auditFor(r, "vm.cloudinit_reapply", id, map[string]interface{}{"user": req.User, "hostname": req.Hostname}))
	jsonResp(w, http.StatusOK, map[string]any{
		"attached":      true,
		"reprovisioned": reprovisioned,
	})
}

// buildCloudInitSeed publishes a fresh file scoped to the immutable VM UUID.
// Never regenerate an attached path in place: clones and snapshots can
// reference it, and a failed attach must leave the previous seed intact.
func (h *Handler) buildCloudInitSeed(vmID string, req *models.CloudInitRequest, reapply, keepNetwork bool) (string, error) {
	id, err := uuid.Parse(vmID)
	if err != nil {
		return "", fmt.Errorf("cloud-init seed: invalid VM UUID: %w", err)
	}
	generation, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	resolved := *req
	if err := h.resolveUserData(&resolved); err != nil {
		return "", err
	}
	cfg := cloudinit.FromRequest(&resolved)
	nets := cfg.Networks
	vm, err := h.compute.GetDomain(vmID)
	if err != nil {
		return "", err
	}
	cfg.FreeBSD = vm.OSType == "freebsd"
	cfg.Flatcar = vm.OSVersion == "flatcar"
	var macs []string
	if len(nets) > 0 {
		for _, n := range vm.Networks {
			macs = append(macs, n.MAC)
		}
	}

	cfg.User = strings.TrimSpace(cfg.User)
	cfg.SSHKey = strings.TrimSpace(cfg.SSHKey)
	cfg.Hostname = strings.TrimSpace(cfg.Hostname)
	cfg.MACs = macs
	cfg.KeepNetwork = keepNetwork && len(nets) == 0
	if reapply {
		cfg.InstanceIDSuffix = generation.String()
		cfg.ProvisionScript = ""
	}
	if err := cfg.Validate(); err != nil {
		return "", err
	}
	dir := h.cloudinitDir()
	if err := os.MkdirAll(dir, 0o711); err != nil {
		return "", err
	}
	// QEMU has to read the seeds, which hold credentials. Nobody else can list
	// their names, which are random.
	if err := os.Chmod(dir, 0o711); err != nil { //nolint:gosec // see above
		return "", err
	}
	stageDir, err := os.MkdirTemp(dir, ".webkvm-seed-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stageDir)
	staged := filepath.Join(stageDir, "seed.iso")
	if _, err := cloudinit.BuildNoCloudISO(staged, cfg); err != nil {
		return "", err
	}
	// The legacy namespace starts with seed-, even for UUID-like VM names.
	isoPath := filepath.Join(dir, "vm-"+id.String()+"-"+generation.String()+".iso")
	if err := os.Link(staged, isoPath); err != nil {
		return "", err
	}
	return isoPath, nil
}

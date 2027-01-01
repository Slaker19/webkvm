package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/models"
	"webkvm/internal/pve"
	"webkvm/internal/sysutil"
	"webkvm/internal/vzdump"
)

// The migration page manages a list of Proxmox sources. Each one is prepared
// once (SSH key authorised, host key confirmed, API token created) and then
// used for any number of imports. Credentials live in one file with 0600
// permissions; nothing is ever written to the audit log except the host.

// pveRequest is the body shared by the connection endpoints.
type pveRequest struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	SSHPort     int    `json:"ssh_port"`
	Password    string `json:"password"`
	Insecure    bool   `json:"insecure"`
	Fingerprint struct {
		KeyType    string `json:"key_type"`
		SHA256     string `json:"sha256"`
		KnownHosts string `json:"known_hosts"`
	} `json:"fingerprint"`

	// Advanced path: an existing token and key instead of the password wizard.
	TokenID     string `json:"token_id"`
	TokenSecret string `json:"token_secret"`
	SSHKeyPath  string `json:"ssh_key_path"`

	// Import fields.
	Node      string `json:"node"`
	VMID      int    `json:"vmid"`
	Type      string `json:"type"`
	Name      string `json:"name"`
	Pool      string `json:"pool"`
	Network   string `json:"network"`
	KeepMAC   bool   `json:"keep_mac"`
	Autostart bool   `json:"autostart"`
	Mode      string `json:"mode"`
	NetMode   string `json:"net_mode"`
	NetIP     string `json:"net_ip"`
	NetGW     string `json:"net_gw"`
	// TempDir is where the Proxmox node keeps the temporary copy. Empty means
	// /var/tmp, the default every PVE install has.
	TempDir string `json:"temp_dir"`
}

func (h *Handler) pveSources() *pve.Sources {
	return &pve.Sources{Path: filepath.Join(h.cfg.DataDir, "pve-sources.json")}
}

// apiClientFor builds the API client for one saved source, verified against
// the certificate captured when it was connected.
func apiClientFor(conn pve.Connection) (*pve.APIClient, error) {
	api, err := pve.NewAPIClient(conn.Host, conn.Port, conn.TokenID, conn.TokenSecret, false)
	if err != nil {
		return nil, err
	}
	api.TrustCert(conn.TLSCert)
	return api, nil
}

// sshRunnerFor builds the SSH client for a saved source: the cluster key,
// whose host key the source was provisioned against.
func (h *Handler) sshRunnerFor(conn pve.Connection) (*pve.SSHRunner, error) {
	if h.sshKeys == nil {
		return nil, errors.New("this server has no cluster SSH key store")
	}
	keyPath := conn.SSHKeyPath
	if keyPath == "" {
		keyPath = h.sshKeys.KeyPath()
	}
	return &pve.SSHRunner{
		User:           "root",
		Host:           conn.Host,
		Port:           conn.SSHPort,
		KeyPath:        keyPath,
		KnownHostsPath: h.sshKeys.KnownHostsPath(),
	}, nil
}

func sourceHost(r *http.Request) string {
	return strings.TrimSpace(chi.URLParam(r, "host"))
}

// ListPVESources returns the saved nodes, without their secrets.
func (h *Handler) ListPVESources(w http.ResponseWriter, r *http.Request) {
	list, err := h.pveSources().LoadAll()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonResp(w, http.StatusOK, map[string]any{"sources": pve.PublicSources(list)})
}

// ProbePVE checks a node and reports its host key for the operator to confirm.
func (h *Handler) ProbePVE(w http.ResponseWriter, r *http.Request) {
	var req pveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Host) == "" || req.Password == "" {
		jsonErr(w, http.StatusBadRequest, "host and password are required")
		return
	}
	fp, version, err := pve.Probe(r.Context(), req.Host, req.SSHPort, req.Password)
	if err != nil {
		jsonErr(w, http.StatusBadGateway, err.Error())
		return
	}
	jsonResp(w, http.StatusOK, map[string]any{"fingerprint": fp, "pve_version": version})
}

// AddPVESource prepares and stores a node. With a password it provisions the
// token and key; with a token it only verifies and pins what already exists.
func (h *Handler) AddPVESource(w http.ResponseWriter, r *http.Request) {
	var req pveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Host) == "" {
		jsonErr(w, http.StatusBadRequest, "host is required")
		return
	}
	if h.sshKeys == nil {
		jsonErr(w, http.StatusServiceUnavailable, "this server has no cluster SSH key store")
		return
	}

	var conn pve.Connection
	var err error
	switch {
	case strings.TrimSpace(req.Password) != "":
		if req.Fingerprint.KnownHosts == "" {
			jsonErr(w, http.StatusBadRequest, "confirm the node fingerprint first")
			return
		}
		info, ierr := h.sshKeys.Info()
		if ierr != nil || !info.Configured {
			info, ierr = h.sshKeys.Generate()
			if ierr != nil {
				jsonErr(w, http.StatusInternalServerError, "creating the cluster SSH key: "+ierr.Error())
				return
			}
		}
		conn, err = pve.Provision(r.Context(), pve.ProvisionOptions{
			Host:        req.Host,
			Port:        req.Port,
			SSHPort:     req.SSHPort,
			Password:    req.Password,
			Fingerprint: pve.HostFingerprint{KeyType: req.Fingerprint.KeyType, SHA256: req.Fingerprint.SHA256, KnownHosts: req.Fingerprint.KnownHosts},
			KnownHosts:  h.sshKeys.KnownHostsPath(),
			ClusterKey:  h.sshKeys.KeyPath(),
			ClusterPub:  info.PublicKey,
		})
	case strings.TrimSpace(req.TokenSecret) != "":
		conn, err = h.adoptExistingNode(r, req)
	default:
		jsonErr(w, http.StatusBadRequest, "send the root password (or a token id and secret)")
		return
	}
	if err != nil {
		jsonErr(w, http.StatusBadGateway, err.Error())
		return
	}
	conn.Password = ""
	if err := h.pveSources().Put(conn); err != nil {
		jsonErr(w, http.StatusInternalServerError, "saving the source: "+err.Error())
		return
	}
	h.audit.Log(auditFor(r, "pve.source_add", "pending", map[string]any{
		"host": conn.Host, "port": conn.Port, "fingerprint": conn.Fingerprint,
	}))
	jsonResp(w, http.StatusCreated, map[string]any{"source": pve.PublicConnection(conn)})
}

// adoptExistingNode takes a token the operator already created. It verifies
// it, pins the API certificate and, when a key is given, checks that the node
// already trusts it.
func (h *Handler) adoptExistingNode(r *http.Request, req pveRequest) (pve.Connection, error) {
	port := req.Port
	if port == 0 {
		port = 8006
	}
	cert, err := pve.TLSCertFingerprint(r.Context(), req.Host, port)
	if err != nil {
		return pve.Connection{}, err
	}
	api, err := pve.NewAPIClient(req.Host, port, req.TokenID, req.TokenSecret, true)
	if err != nil {
		return pve.Connection{}, err
	}
	api.TrustCert(cert)
	if _, err := api.ListGuests(r.Context()); err != nil {
		return pve.Connection{}, err
	}
	sshPort := req.SSHPort
	if sshPort == 0 {
		sshPort = 22
	}
	// The migration itself needs the key, so check it now rather than at the
	// first import.
	runner := &pve.SSHRunner{
		User: "root", Host: req.Host, Port: sshPort,
		KeyPath: req.SSHKeyPath, KnownHostsPath: h.sshKeys.KnownHostsPath(),
	}
	if runner.KeyPath == "" {
		runner.KeyPath = h.sshKeys.KeyPath()
	}
	if _, err := runner.Check(r.Context()); err != nil {
		return pve.Connection{}, fmt.Errorf("the node does not accept the SSH key yet: %w", err)
	}
	return pve.Connection{
		Host:        req.Host,
		Port:        port,
		SSHPort:     sshPort,
		TokenID:     req.TokenID,
		TokenSecret: req.TokenSecret,
		TLSCert:     cert,
		SSHKeyPath:  req.SSHKeyPath,
		ConnectedAt: time.Now().UTC(),
	}, nil
}

// TestPVESource re-checks a saved node end to end.
func (h *Handler) TestPVESource(w http.ResponseWriter, r *http.Request) {
	host := sourceHost(r)
	conn, ok, err := h.pveSources().Get(host)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		jsonErr(w, http.StatusNotFound, "unknown source: "+host)
		return
	}
	api, err := apiClientFor(conn)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	guests, err := api.ListGuests(r.Context())
	if err != nil {
		jsonErr(w, http.StatusBadGateway, err.Error())
		return
	}
	jsonResp(w, http.StatusOK, map[string]any{"ok": true, "guests": len(guests)})
}

// RemovePVESource deletes the credentials it created and forgets the node.
func (h *Handler) RemovePVESource(w http.ResponseWriter, r *http.Request) {
	host := sourceHost(r)
	conn, ok, err := h.pveSources().Get(host)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		jsonErr(w, http.StatusNotFound, "unknown source: "+host)
		return
	}
	pub := ""
	if h.sshKeys != nil {
		if info, ierr := h.sshKeys.Info(); ierr == nil {
			pub = info.PublicKey
		}
	}
	if runner, rerr := h.sshRunnerFor(conn); rerr == nil {
		if derr := pve.Deprovision(r.Context(), conn, runner, pub); derr != nil {
			// Forgetting it locally still matters: a token whose node is gone
			// only confuses the next attempt.
			slog.Warn("pve_deprovision_failed", "host", conn.Host, "err", derr.Error())
		}
	}
	if err := h.pveSources().Delete(host); err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.audit.Log(auditFor(r, "pve.source_remove", "pending", map[string]any{"host": host}))
	jsonResp(w, http.StatusOK, map[string]any{"removed": true})
}

// ListPVESourceGuests returns the guests of one source.
func (h *Handler) ListPVESourceGuests(w http.ResponseWriter, r *http.Request) {
	host := sourceHost(r)
	conn, ok, err := h.pveSources().Get(host)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		jsonErr(w, http.StatusNotFound, "unknown source: "+host)
		return
	}
	api, err := apiClientFor(conn)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	guests, err := api.ListGuests(r.Context())
	if err != nil {
		jsonErr(w, http.StatusBadGateway, err.Error())
		return
	}
	jsonResp(w, http.StatusOK, map[string]any{"guests": guests})
}

// ImportFromPVESource migrates one guest out of a saved source.
func (h *Handler) ImportFromPVESource(w http.ResponseWriter, r *http.Request) {
	host := sourceHost(r)
	conn, ok, err := h.pveSources().Get(host)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		jsonErr(w, http.StatusNotFound, "unknown source: "+host)
		return
	}
	var req pveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	if req.VMID <= 0 {
		jsonErr(w, http.StatusBadRequest, "vmid is required")
		return
	}
	guestType := pve.GuestType(req.Type)
	if guestType == "" {
		guestType = pve.TypeQEMU
	}
	if guestType != pve.TypeQEMU && guestType != pve.TypeLXC {
		jsonErr(w, http.StatusBadRequest, "type must be qemu or lxc")
		return
	}
	pool := strings.TrimSpace(req.Pool)
	if pool == "" {
		pool = config.DiskPoolName
	}
	wantPurpose := compute.PoolPurposeDisk
	if guestType == pve.TypeLXC {
		wantPurpose = compute.PoolPurposeContainer
	}
	// A QEMU guest must not be imported into a container pool (or the
	// other way round): checking here fails before vzdump runs on the node.
	if err := h.assertPoolPurposeAny(pool, wantPurpose); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if name := strings.TrimSpace(req.Name); name != "" {
		if err := validateVMName(name); err != nil {
			jsonErr(w, http.StatusBadRequest, "invalid name: "+err.Error())
			return
		}
	}
	switch req.Mode {
	case "", "snapshot", "suspend", "stop":
	default:
		jsonErr(w, http.StatusBadRequest, `mode must be "snapshot", "suspend" or "stop"`)
		return
	}
	if req.Network != "" {
		if err := validateVMName(req.Network); err != nil {
			jsonErr(w, http.StatusBadRequest, "invalid network: "+err.Error())
			return
		}
	}
	if err := validateRemoteDir(req.TempDir); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	node := strings.TrimSpace(req.Node)
	if node == "" {
		jsonErr(w, http.StatusBadRequest, "node is required")
		return
	}
	api, err := apiClientFor(conn)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	ssh, err := h.sshRunnerFor(conn)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	h.audit.Log(auditFor(r, "pve.import", "pending", map[string]any{
		"action": "start", "host": conn.Host, "vmid": req.VMID,
		"type": string(guestType), "pool": pool, "name": req.Name,
	}))

	tmp, err := os.MkdirTemp("", "webkvm-pve-*")
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer os.RemoveAll(tmp)

	res, err := pve.Import(r.Context(), pve.Options{
		API:      api,
		SSH:      ssh,
		Node:     node,
		VMID:     req.VMID,
		Type:     guestType,
		Name:     strings.TrimSpace(req.Name),
		Mode:     req.Mode,
		Network:  req.Network,
		KeepMAC:  req.KeepMAC,
		WorkBase: strings.TrimSpace(req.TempDir),
		LocalDir: tmp,
	})
	if err != nil {
		h.audit.Log(auditFor(r, "pve.import_failed", "unknown", map[string]any{
			"host": conn.Host, "vmid": req.VMID, "error": err.Error(),
		}))
		jsonErr(w, http.StatusBadGateway, err.Error())
		return
	}
	defer os.Remove(res.ArchivePath)

	fi, err := os.Stat(res.ArchivePath)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	opts := compute.ImportOpts{Admin: true, Network: req.Network, KeepMAC: req.KeepMAC}
	if req.Autostart {
		on := true
		opts.Autostart = &on
	}
	importName := strings.TrimSpace(req.Name)
	if importName == "" {
		importName = res.Name
	}
	netPlan, nerr := parseNetPlan(req.NetMode, req.NetIP, req.NetGW)
	if nerr != nil {
		jsonErr(w, http.StatusBadRequest, nerr.Error())
		return
	}
	uuid, resolvedName, warnings, format, err := h.importLocalArchive(
		res.ArchivePath, filepath.Base(res.ArchivePath), fi.Size(),
		importName, pool, false, opts, netPlan,
	)
	if err != nil {
		h.audit.Log(auditFor(r, "pve.import_failed", "unknown", map[string]any{
			"host": conn.Host, "vmid": req.VMID, "error": err.Error(),
		}))
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, _ = h.compute.UpdateVMMeta(uuid, importedMetaUpdate(""))
	warnings = append(res.Warnings, warnings...)
	h.audit.Log(auditFor(r, "pve.import", uuid, map[string]any{
		"action": "done", "host": conn.Host, "vmid": req.VMID,
		"name": resolvedName, "warnings": len(warnings),
	}))
	jsonResp(w, http.StatusCreated, map[string]any{
		"status":   "imported",
		"id":       uuid,
		"name":     resolvedName,
		"format":   format,
		"vmid":     req.VMID,
		"warnings": warnings,
	})
}

// PreflightPVESource answers, before any backup starts, whether an import can
// succeed: the guest exists, the node has the tools and room, and the
// destination pool, name and network are usable. The page only enables Import
// when every line is OK.
func (h *Handler) PreflightPVESource(w http.ResponseWriter, r *http.Request) {
	host := sourceHost(r)
	conn, ok, err := h.pveSources().Get(host)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		jsonErr(w, http.StatusNotFound, "unknown source: "+host)
		return
	}
	var req pveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	if req.VMID <= 0 {
		jsonErr(w, http.StatusBadRequest, "vmid is required")
		return
	}
	guestType := pve.GuestType(req.Type)
	if guestType == "" {
		guestType = pve.TypeQEMU
	}
	if guestType != pve.TypeQEMU && guestType != pve.TypeLXC {
		jsonErr(w, http.StatusBadRequest, "type must be qemu or lxc")
		return
	}
	if err := validateRemoteDir(req.TempDir); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	api, err := apiClientFor(conn)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	ssh, err := h.sshRunnerFor(conn)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	checks, err := pve.NodePreflightChecks(r.Context(), pve.NodePreflightOptions{
		API:      api,
		SSH:      ssh,
		Node:     strings.TrimSpace(req.Node),
		VMID:     req.VMID,
		Type:     guestType,
		WorkBase: strings.TrimSpace(req.TempDir),
	})
	if err != nil {
		jsonErr(w, http.StatusBadGateway, err.Error())
		return
	}
	pool := strings.TrimSpace(req.Pool)
	if pool == "" {
		pool = config.DiskPoolName
	}
	checks = append(checks, h.destinationChecks(req, pool, guestType)...)
	allOK := true
	for _, c := range checks {
		allOK = allOK && c.OK
	}
	jsonResp(w, http.StatusOK, map[string]any{"checks": checks, "ok": allOK})
}

// destinationChecks are the WebKVM-side preflight lines: they need no node.
func (h *Handler) destinationChecks(req pveRequest, pool string, guestType pve.GuestType) []pve.Check {
	wantPurpose := compute.PoolPurposeDisk
	if guestType == pve.TypeLXC {
		wantPurpose = compute.PoolPurposeContainer
	}
	poolCheck := pve.Check{ID: "pool", OK: true, Detail: "el pool " + pool + " puede guardar el invitado"}
	if err := h.assertPoolPurposeAny(pool, wantPurpose); err != nil {
		poolCheck = pve.Check{ID: "pool", Detail: err.Error()}
	}
	checks := []pve.Check{poolCheck}

	if name := strings.TrimSpace(req.Name); name != "" {
		c := pve.Check{ID: "name", OK: true, Detail: fmt.Sprintf("el nombre %q está libre", name)}
		if err := validateVMName(name); err != nil {
			c = pve.Check{ID: "name", Detail: err.Error()}
		} else if taken, terr := h.vmNameTaken(name); terr != nil {
			// An unverifiable name is not a pass: reporting OK:true here let
			// an import collide with an existing instance.
			c = pve.Check{ID: "name", Detail: "no se pudo comprobar si el nombre está libre: " + terr.Error()}
		} else if taken {
			c = pve.Check{ID: "name", Detail: fmt.Sprintf("ya existe una instancia llamada %q", name)}
		}
		checks = append(checks, c)
	}

	if netName := strings.TrimSpace(req.Network); netName != "" {
		c := pve.Check{ID: "network", OK: true, Detail: "la red " + netName + " existe"}
		networks, nerr := h.compute.ListNetworks()
		found := false
		for _, n := range networks {
			if n.Name == netName {
				found = true
				break
			}
		}
		if nerr != nil && !found {
			c = pve.Check{ID: "network", Detail: "no se pudo comprobar la red: " + nerr.Error()}
		} else if !found {
			c = pve.Check{ID: "network", Detail: fmt.Sprintf("la red %q no existe en WebKVM", netName)}
		}
		checks = append(checks, c)
	}
	return checks
}

func (h *Handler) vmNameTaken(name string) (bool, error) {
	vms, err := h.compute.ListDomains()
	if err != nil {
		return false, err
	}
	for _, vm := range vms {
		if strings.EqualFold(vm.Name, name) {
			return true, nil
		}
	}
	return false, nil
}

// DiscoverPVEHosts scans the local subnets for Proxmox nodes. It is an active
// scan, so it is admin-only and the page says so.
func (h *Handler) DiscoverPVEHosts(w http.ResponseWriter, r *http.Request) {
	hosts := pve.Discover(r.Context(), 0)
	if hosts == nil {
		hosts = []pve.DiscoveredNode{}
	}
	h.audit.Log(auditFor(r, "pve.discover", "pending", map[string]any{"found": len(hosts)}))
	jsonResp(w, http.StatusOK, map[string]any{"hosts": hosts})
}

// validateRemoteDir keeps the operator-supplied directory a plain absolute
// path: it is interpolated into a shell command on the node.
func validateRemoteDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}
	if err := pve.ValidRemoteDir(dir); err != nil {
		return fmt.Errorf("temp_dir must be an absolute path without . or .., for example /var/tmp")
	}
	return nil
}

type pveBrowseRequest struct {
	Path string `json:"path"`
}

// BrowsePVESource lists subdirectories of a path on a saved Proxmox node over SSH.
func (h *Handler) BrowsePVESource(w http.ResponseWriter, r *http.Request) {
	host := sourceHost(r)
	conn, ok, err := h.pveSources().Get(host)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		jsonErr(w, http.StatusNotFound, "unknown source: "+host)
		return
	}
	var req pveBrowseRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	if _, _, verr := pve.ValidateBrowsePath(req.Path); verr != nil {
		jsonErr(w, http.StatusBadRequest, verr.Error())
		return
	}
	ssh, err := h.sshRunnerFor(conn)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	res, err := ssh.Browse(ctx, req.Path)
	if err != nil {
		if errors.Is(err, pve.ErrInvalidBrowsePath) {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writePVESshErr(w, err)
		return
	}
	jsonResp(w, http.StatusOK, res)
}

type pveExportRequest struct {
	Host     string `json:"host"`
	Guest    string `json:"guest"`
	Dir      string `json:"dir"`
	VMID     int    `json:"vmid"`
	Compress *bool  `json:"compress"`
}

// ExportToPVE exports a local Incus container in Proxmox vzdump LXC format
// and uploads it to a saved Proxmox node over SFTP without stopping or
// starting the source container.
func (h *Handler) ExportToPVE(w http.ResponseWriter, r *http.Request) {
	var req pveExportRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}
	host := strings.TrimSpace(req.Host)
	if host == "" {
		jsonErr(w, http.StatusBadRequest, "host is required")
		return
	}
	guest := strings.TrimSpace(req.Guest)
	if guest == "" {
		jsonErr(w, http.StatusBadRequest, "guest is required")
		return
	}
	if req.VMID < 0 {
		jsonErr(w, http.StatusBadRequest, "vmid must be 0 or a positive integer")
		return
	}
	dir, err := pve.ValidateExportDir(req.Dir)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}

	conn, ok, err := h.pveSources().Get(host)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		jsonErr(w, http.StatusNotFound, "unknown source: "+host)
		return
	}
	if h.compute == nil {
		jsonErr(w, http.StatusServiceUnavailable, "compute backend is not configured")
		return
	}
	vm, err := h.findGuestForPVEExport(guest)
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	if vm.Hypervisor != "incus" || (vm.Type != "" && vm.Type != "container") {
		jsonErr(w, http.StatusBadRequest, "export to Proxmox is only supported for Incus containers")
		return
	}

	ssh, err := h.sshRunnerFor(conn)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	withoutWriteTimeout(w)
	ctx, cancel := context.WithTimeout(r.Context(), sysutil.DiskTimeout)
	defer cancel()

	vmid := req.VMID
	if vmid == 0 {
		vmid, err = ssh.NextVMID(ctx)
		if err != nil {
			h.audit.Log(auditFor(r, "pve.export_failed", vm.ID, map[string]any{"host": conn.Host, "guest": vm.Name, "error": err.Error()}))
			writePVESshErr(w, err)
			return
		}
	} else {
		exists, verr := ssh.VMIDExists(ctx, vmid)
		if verr != nil {
			h.audit.Log(auditFor(r, "pve.export_failed", vm.ID, map[string]any{"host": conn.Host, "guest": vm.Name, "vmid": vmid, "error": verr.Error()}))
			writePVESshErr(w, verr)
			return
		}
		if exists {
			errMsg := fmt.Sprintf("vmid %d already exists on Proxmox", vmid)
			h.audit.Log(auditFor(r, "pve.export_failed", vm.ID, map[string]any{"host": conn.Host, "guest": vm.Name, "vmid": vmid, "error": errMsg}))
			jsonErr(w, http.StatusConflict, errMsg)
			return
		}
	}

	warnings := h.pveExportWarnings(vm)

	zstdLevel := 19
	if req.Compress != nil && !*req.Compress {
		zstdLevel = 1
	}

	tmpOut, err := os.CreateTemp("", "webkvm-pve-export-*.tar.zst")
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "create tmpfile: "+err.Error())
		return
	}
	tmpPath := tmpOut.Name()
	defer func() {
		_ = tmpOut.Close()
		_ = os.Remove(tmpPath)
	}()

	pr, pw := io.Pipe()
	exportDone := make(chan error, 1)
	go func() {
		_, eerr := h.compute.ExportDomain(ctx, vm.ID, compute.ExportBackupOptions{}, pw)
		_ = pw.CloseWithError(eerr)
		exportDone <- eerr
	}()

	convErr := vzdump.ExportToProxmox(pr, tmpOut, zstdLevel)
	_ = pr.Close()
	exportErr := <-exportDone
	if convErr != nil || exportErr != nil {
		errToReport := convErr
		if errToReport == nil {
			errToReport = exportErr
		}
		h.audit.Log(auditFor(r, "pve.export_failed", vm.ID, map[string]any{"host": conn.Host, "guest": vm.Name, "vmid": vmid, "error": errToReport.Error()}))
		if errors.Is(errToReport, context.DeadlineExceeded) {
			jsonErr(w, http.StatusGatewayTimeout, "export timed out: "+errToReport.Error())
			return
		}
		jsonErr(w, http.StatusInternalServerError, "export failed: "+errToReport.Error())
		return
	}
	if err := tmpOut.Sync(); err != nil {
		jsonErr(w, http.StatusInternalServerError, "sync tmpfile: "+err.Error())
		return
	}
	if err := tmpOut.Close(); err != nil {
		jsonErr(w, http.StatusInternalServerError, "close tmpfile: "+err.Error())
		return
	}
	fi, err := os.Stat(tmpPath)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "stat tmpfile: "+err.Error())
		return
	}
	size := fi.Size()

	freeBytes, err := ssh.RemoteFreeBytes(ctx, dir)
	if err != nil {
		h.audit.Log(auditFor(r, "pve.export_failed", vm.ID, map[string]any{"host": conn.Host, "guest": vm.Name, "vmid": vmid, "error": err.Error()}))
		writePVESshErr(w, err)
		return
	}
	if freeBytes < size {
		errMsg := fmt.Sprintf("insufficient free space in %s: need %d bytes, available %d bytes", dir, size, freeBytes)
		h.audit.Log(auditFor(r, "pve.export_failed", vm.ID, map[string]any{"host": conn.Host, "guest": vm.Name, "vmid": vmid, "error": errMsg}))
		jsonErr(w, http.StatusConflict, errMsg)
		return
	}

	remotePath := path.Join(dir, pve.VzdumpLXCFilename(vmid, time.Now()))
	if err := ssh.Upload(ctx, tmpPath, remotePath); err != nil {
		h.audit.Log(auditFor(r, "pve.export_failed", vm.ID, map[string]any{"host": conn.Host, "guest": vm.Name, "vmid": vmid, "error": err.Error()}))
		writePVESshErr(w, err)
		return
	}
	remoteSize, err := ssh.RemoteStatSize(ctx, remotePath)
	if err != nil {
		_ = ssh.RemoteRemove(context.WithoutCancel(ctx), remotePath)
		h.audit.Log(auditFor(r, "pve.export_failed", vm.ID, map[string]any{"host": conn.Host, "guest": vm.Name, "vmid": vmid, "error": err.Error()}))
		writePVESshErr(w, err)
		return
	}
	if remoteSize != size {
		_ = ssh.RemoteRemove(context.WithoutCancel(ctx), remotePath)
		errMsg := fmt.Sprintf("remote size mismatch for %s: got %d bytes, expected %d bytes", remotePath, remoteSize, size)
		h.audit.Log(auditFor(r, "pve.export_failed", vm.ID, map[string]any{"host": conn.Host, "guest": vm.Name, "vmid": vmid, "error": errMsg}))
		jsonErr(w, http.StatusBadGateway, errMsg)
		return
	}

	h.audit.Log(auditFor(r, "pve.export", vm.ID, map[string]any{
		"host": conn.Host, "guest": vm.Name, "vmid": vmid, "path": remotePath, "size": size,
	}))
	jsonResp(w, http.StatusOK, map[string]any{
		"path":     remotePath,
		"size":     size,
		"vmid":     vmid,
		"warnings": warnings,
	})
}

func (h *Handler) findGuestForPVEExport(guest string) (models.VM, error) {
	vm, err := h.compute.GetDomain(guest)
	if err == nil {
		return vm, nil
	}
	vms, lerr := h.compute.ListDomains()
	if lerr != nil {
		return models.VM{}, err
	}
	for _, candidate := range vms {
		if candidate.ID == guest || candidate.Name == guest {
			return candidate, nil
		}
	}
	return models.VM{}, err
}

func (h *Handler) pveExportWarnings(vm models.VM) []string {
	warnings := []string{}
	if snaps, err := h.compute.ListSnapshots(vm.ID); err == nil && len(snaps) > 0 {
		names := make([]string, 0, len(snaps))
		for _, s := range snaps {
			if s.Name != "" {
				names = append(names, s.Name)
			} else if s.ID != "" {
				names = append(names, s.ID)
			}
		}
		if len(names) > 0 {
			warnings = append(warnings, fmt.Sprintf("El contenedor tiene %d snapshot(s) en Incus (%s): no se migran.", len(snaps), strings.Join(names, ", ")))
		} else {
			warnings = append(warnings, fmt.Sprintf("El contenedor tiene %d snapshot(s) en Incus: no se migran.", len(snaps)))
		}
	}
	if vm.Privileged {
		warnings = append(warnings, "El contenedor es privilegiado (security.privileged=true): revisa el aislamiento y los permisos al restaurar en Proxmox (unprivileged: 0).")
	}
	if vm.Nesting {
		warnings = append(warnings, "El contenedor tiene features activas (nesting=1): verifica las opciones de features al restaurar en Proxmox.")
	}
	if vm.RawIDMap != "" {
		warnings = append(warnings, "El contenedor tiene raw.idmap configurado: el mapeo personalizado de UID/GID no se traslada automáticamente a pct.conf.")
	}
	if vm.GPU {
		warnings = append(warnings, "El contenedor tiene passthrough de GPU: la asignación de dispositivos no se migra automáticamente.")
	}
	if len(vm.SharedFolders) > 0 {
		warnings = append(warnings, "El contenedor tiene carpetas compartidas: los puntos de montaje del host no se migran automáticamente.")
	}
	return warnings
}

func writePVESshErr(w http.ResponseWriter, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		jsonErr(w, http.StatusGatewayTimeout, err.Error())
		return
	}
	jsonErr(w, http.StatusBadGateway, err.Error())
}

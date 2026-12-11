package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"webkvm/internal/pve"
)

// runPve implements `webkvm-cli pve list|import`: it reads a guest out of a
// Proxmox node and hands the resulting archive to the normal import endpoint,
// so the destination goes through the same hardened path as a manual upload.
func runPve(c *client, cmd []string, insecure bool) error {
	if len(cmd) < 2 {
		return fmt.Errorf("pve requires a subcommand (list|import|preflight|discover)")
	}
	// Ctrl-C must cancel the migration, not abandon it: the engine removes its
	// temporary directory on the node when the context is done.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch cmd[1] {
	case "list":
		flags, _ := parseFlags(cmd[2:])
		api, err := pveClientFromFlags(flags, insecure)
		if err != nil {
			return err
		}
		guests, err := api.ListGuests(ctx)
		if err != nil {
			return err
		}
		if jsonOutput {
			b, _ := json.MarshalIndent(guests, "", "  ")
			fmt.Println(string(b))
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "VMID\tTYPE\tNAME\tNODE\tSTATUS\tVCPU\tRAM\tDISK\tSNAPSHOTS")
		for _, g := range guests {
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%d\t%d MB\t%d GB\t%d\n",
				g.VMID, g.Type, g.Name, g.Node, g.Status, g.VCPUs, g.MemoryMB, g.DisksGB, g.Snapshots)
		}
		return w.Flush()

	case "import":
		return runPveImport(ctx, c, cmd[2:], insecure)

	case "preflight":
		return runPvePreflight(c, cmd[2:])

	case "discover":
		return runPveDiscover(c)
	default:
		return fmt.Errorf("unknown pve subcommand %q (list|import|preflight|discover)", cmd[1])
	}
}

func pveClientFromFlags(flags map[string]string, insecure bool) (*pve.APIClient, error) {
	host := flags["host"]
	secret := flags["token-secret"]
	tokenID := flags["token-id"]
	var storedCert string
	port := 8006
	if v, ok := flags["port"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			port = n
		}
	}
	if secret == "" {
		secret = os.Getenv("PVE_TOKEN_SECRET")
	}
	if secret == "" || host == "" || tokenID == "" {
		// Fall back to the connection the web wizard saved, so a routine
		// migration does not repeat any credential.
		if conn, ok := loadStoredConnection(flags["host"]); ok {
			host, tokenID, secret = conn.Host, conn.TokenID, conn.TokenSecret
			storedCert = conn.TLSCert
			if _, given := flags["port"]; !given && conn.Port > 0 {
				port = conn.Port
			}
		}
	}
	if host == "" {
		return nil, fmt.Errorf("--host is required (or connect the node once from the web UI)")
	}
	if secret == "" {
		return nil, fmt.Errorf("--token-secret (or PVE_TOKEN_SECRET) is required (or connect the node once from the web UI)")
	}
	if tokenID == "" {
		return nil, fmt.Errorf("--token-id is required (or connect the node once from the web UI)")
	}
	// The Proxmox certificate is self-signed by default; --insecure (already
	// used for the WebKVM API) is what opts out of verification.
	api, err := pve.NewAPIClient(host, port, tokenID, secret, insecure)
	if err != nil {
		return nil, err
	}
	if storedCert != "" {
		api.TrustCert(storedCert)
	}
	return api, nil
}

func pveSSHFromFlags(flags map[string]string) (*pve.SSHRunner, error) {
	key := flags["ssh-key"]
	known := flags["known-hosts"]
	if key == "" {
		// Default to the cluster SSH key WebKVM already manages, so the
		// operator does not have to pass a path for a routine migration.
		dir := filepath.Join(cliDataDir(), "cluster-ssh")
		key = filepath.Join(dir, "id_ed25519")
		if known == "" {
			known = filepath.Join(dir, "known_hosts")
		}
		if _, err := os.Stat(key); err != nil {
			return nil, fmt.Errorf("no cluster SSH key at %s; create one in Nodes → cluster access, or pass --ssh-key", key)
		}
	}
	port := 22
	if v, ok := flags["ssh-port"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			port = n
		}
	}
	user := flags["ssh-user"]
	if user == "" {
		user = "root"
	}
	host := flags["ssh-host"]
	if host == "" {
		host = flags["host"]
	}
	return &pve.SSHRunner{
		User:            user,
		Host:            host,
		Port:            port,
		KeyPath:         key,
		KnownHostsPath:  known,
		InsecureHostKey: flags["insecure-host-key"] == "true",
	}, nil
}

// loadStoredConnection reads the sources prepared from the web page. An
// explicit --host picks one; without it, a single saved source is used.
func loadStoredConnection(host string) (pve.Connection, bool) {
	store := &pve.Sources{Path: filepath.Join(cliDataDir(), "pve-sources.json")}
	list, err := store.LoadAll()
	if err != nil || len(list) == 0 {
		return pve.Connection{}, false
	}
	if host != "" {
		c, ok, gerr := store.Get(host)
		return c, ok && gerr == nil
	}
	if len(list) == 1 {
		return list[0], true
	}
	return pve.Connection{}, false
}

// cliDataDir mirrors the resolution the rest of the CLI uses for the local
// data directory.
func cliDataDir() string {
	if v := os.Getenv("DATA_DIR"); v != "" {
		return v
	}
	return "/opt/webkvm"
}

// runPvePreflight asks the server the same questions the page asks before an
// import: guest, tools, free space, pool, name and network. It exits non-zero
// when a line fails, so a script can gate on it.
func runPvePreflight(c *client, args []string) error {
	flags, _ := parseFlags(args)
	host := flags["host"]
	if host == "" {
		return fmt.Errorf("pve preflight requires --host <proxmox>")
	}
	vmid, err := strconv.Atoi(flags["vmid"])
	if err != nil || vmid <= 0 {
		return fmt.Errorf("pve preflight requires --vmid <id>")
	}
	body := map[string]any{
		"vmid":     vmid,
		"type":     flags["type"],
		"node":     flags["node"],
		"name":     flags["name"],
		"pool":     flags["pool"],
		"network":  flags["network"],
		"temp_dir": flags["temp-dir"],
	}
	data, err := c.post("/api/pve/sources/"+url.PathEscape(host)+"/preflight", body)
	if err != nil {
		return err
	}
	var res struct {
		OK     bool        `json:"ok"`
		Checks []pve.Check `json:"checks"`
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return err
	}
	if jsonOutput {
		return printRawJSON(data)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "CHECK	OK	DETAIL")
	for _, ck := range res.Checks {
		mark := "no"
		if ck.OK {
			mark = "si"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", ck.ID, mark, ck.Detail)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if !res.OK {
		return fmt.Errorf("la comprobación previa no pasa: corrige las líneas marcadas como no")
	}
	return nil
}

// runPveDiscover scans the local network for Proxmox nodes from the server.
func runPveDiscover(c *client) error {
	data, err := c.post("/api/pve/discover", map[string]any{})
	if err != nil {
		return err
	}
	if jsonOutput {
		return printRawJSON(data)
	}
	var res struct {
		Hosts []pve.DiscoveredNode `json:"hosts"`
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return err
	}
	if len(res.Hosts) == 0 {
		fmt.Println("no se ha encontrado ningún Proxmox en la red del servidor")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ADDRESS\tNODE\tVERSION")
	for _, h := range res.Hosts {
		version := h.Version
		if version == "" {
			version = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", h.Address, h.Node, version)
	}
	return w.Flush()
}

func runPveImport(ctx context.Context, c *client, args []string, insecure bool) error {
	flags, _ := parseFlags(args)
	if flags["host"] == "" {
		return fmt.Errorf("pve import requires --host <proxmox>")
	}
	vmid, err := strconv.Atoi(flags["vmid"])
	if err != nil || vmid <= 0 {
		return fmt.Errorf("pve import requires --vmid <id>")
	}
	api, err := pveClientFromFlags(flags, insecure)
	if err != nil {
		return err
	}
	ssh, err := pveSSHFromFlags(flags)
	if err != nil {
		return err
	}
	guestType := pve.GuestType(flags["type"])
	if guestType == "" {
		guestType = pve.TypeQEMU
	}
	if guestType != pve.TypeQEMU && guestType != pve.TypeLXC {
		return fmt.Errorf("--type must be qemu or lxc")
	}
	node := flags["node"]
	if node == "" {
		guests, gerr := api.ListGuests(ctx)
		if gerr != nil {
			return gerr
		}
		for _, g := range guests {
			if g.VMID == vmid {
				node = g.Node
				break
			}
		}
		if node == "" {
			return fmt.Errorf("guest %d not found; pass --node explicitly", vmid)
		}
	}

	tmp, err := os.MkdirTemp("", "webkvm-pve-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	fmt.Fprintf(os.Stderr, "pve: migrando %s %d desde %s…\n", guestType, vmid, flags["host"])
	res, err := pve.Import(ctx, pve.Options{
		API:      api,
		SSH:      ssh,
		Node:     node,
		VMID:     vmid,
		Type:     guestType,
		Name:     flags["name"],
		Mode:     flags["mode"],
		Network:  flags["network"],
		KeepMAC:  flags["keep-mac"] == "true",
		WorkBase: flags["temp-dir"],
		LocalDir: tmp,
		Progress: func(pct int, stage string) {
			fmt.Fprintf(os.Stderr, "\r%3d%% %-10s", pct, stage)
		},
	})
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return err
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(os.Stderr, "aviso: %s\n", w)
	}

	fields := map[string]string{
		"name":    res.Name,
		"pool":    flags["pool"],
		"network": flags["network"],
	}
	if flags["autostart"] == "true" {
		fields["autostart"] = "true"
	}
	fmt.Fprintf(os.Stderr, "pve: importando %s en WebKVM…\n", filepath.Base(res.ArchivePath))
	body, err := c.upload("/api/vms/import", "file", res.ArchivePath, fields)
	if err != nil {
		return err
	}
	if jsonOutput {
		return printRawJSON(body)
	}
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	fmt.Printf("imported id=%v name=%v format=%v\n", out["id"], out["name"], out["format"])
	if ws, ok := out["warnings"].([]any); ok {
		for _, w := range ws {
			fmt.Printf("aviso: %v\n", w)
		}
	}
	return nil
}

// upload streams a file to a multipart endpoint. It is streamed through a pipe
// so a multi-gigabyte archive is never held in memory, and it uses its own
// client because a migration legitimately takes longer than the default
// timeout.
func (c *client) upload(path, field, filePath string, fields map[string]string) ([]byte, error) {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		f, err := os.Open(filePath)
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		defer f.Close()
		part, err := mw.CreateFormFile(field, filepath.Base(filePath))
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, f); err != nil {
			pw.CloseWithError(err)
			return
		}
		for k, v := range fields {
			if v == "" {
				continue
			}
			if err := mw.WriteField(k, v); err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		pw.CloseWithError(mw.Close())
	}()

	req, err := http.NewRequest("POST", c.server+path, pr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	hc := &http.Client{Timeout: 6 * time.Hour, Transport: c.http.Transport}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(resp.Body, 4<<20)); err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		msg := strings.TrimSpace(buf.String())
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("import: %s", msg)
	}
	return buf.Bytes(), nil
}

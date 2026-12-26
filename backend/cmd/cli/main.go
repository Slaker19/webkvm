// webkvm-cli is a powerful command-line client for the WebKVM REST API.
// It supports zero-token local administration on the host, remote login,
// JSON output mode for scripting, and comprehensive VM/storage/image management.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/term"

	"webkvm/internal/backupcrypt"
	"webkvm/internal/tokens"
)

var (
	jsonOutput bool
)

func main() {
	server := os.Getenv("WEBKVM_SERVER")
	if server == "" {
		server = detectLocalServer()
	}
	tokenFlag := os.Getenv("WEBKVM_TOKEN")
	insecure := os.Getenv("WEBKVM_INSECURE") == "1"

	args := os.Args[1:]
	var command []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--server":
			i++
			if i < len(args) {
				server = args[i]
			}
		case "--token":
			i++
			if i < len(args) {
				tokenFlag = args[i]
			}
		case "--insecure":
			insecure = true
		case "--secure":
			insecure = false
		case "--json":
			jsonOutput = true
		case "-h", "--help", "help":
			usage()
			return
		default:
			command = append(command, args[i])
		}
	}

	if len(command) == 0 {
		usage()
		return
	}

	server = strings.TrimSuffix(server, "/")

	// Handle local/remote login and logout before requiring resolved token
	if command[0] == "login" {
		if err := runLogin(server, insecure, command[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	if command[0] == "ha" {
		// Local, root-only: works without a WebKVM token (it never calls the API).
		os.Exit(runHA(command[1:], defaultHADepsEnv(), jsonOutput))
	}
	if command[0] == "logout" {
		if err := clearCachedTokens(); err != nil {
			fmt.Fprintln(os.Stderr, "error clearing cached tokens:", err)
			os.Exit(1)
		}
		fmt.Println("logged out (cached tokens removed)")
		return
	}

	if _, err := serverOrigin(server); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	// Public health checks and local file work need no credentials. Other commands prefer explicit
	// tokens, then local zero-token authentication, then the origin's cache.
	var token string
	offline := command[0] == "status" || (len(command) > 1 && command[0] == "backup" && command[1] == "decrypt")
	if !offline {
		token = resolveToken(server, tokenFlag)
	}
	if !offline && token == "" {
		fmt.Fprintln(os.Stderr, "error: authentication required.")
		fmt.Fprintln(os.Stderr, "  - Run 'webkvm-cli --server URL login' for the selected server, or")
		fmt.Fprintln(os.Stderr, "  - Run on the host as root for zero-token local access, or")
		fmt.Fprintln(os.Stderr, "  - Provide --token <TOKEN> or WEBKVM_TOKEN environment variable.")
		os.Exit(2)
	}

	if err := run(server, token, insecure, command); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// detectLocalServer reads {DATA_DIR}/config.json (written by the installer
// and the Settings page) so a host-local admin on a custom port or plain
// HTTP does not have to pass --server (GitHub issue #5). Falls back to the
// historical default when the file is missing or unreadable (non-root).
func localDataDir() string {
	if dataDir := os.Getenv("DATA_DIR"); dataDir != "" {
		return dataDir
	}
	return "/opt/webkvm"
}

func detectLocalServer() string {
	dataDir := localDataDir()
	raw, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err == nil {
		var f struct {
			Values map[string]any `json:"values"`
		}
		if json.Unmarshal(raw, &f) == nil {
			scheme := "http"
			if s, _ := f.Values["server.tls_cert"].(string); s != "" {
				scheme = "https"
			}
			if s, _ := f.Values["server.tls_domain"].(string); s != "" {
				scheme = "https"
			}
			// A wildcard bind is not dialable; use loopback instead.
			host := "127.0.0.1"
			if b, _ := f.Values["server.bind_addr"].(string); b != "" && b != "0.0.0.0" && b != "::" && b != "[::]" {
				host = b
			}
			port := 8080
			if p, ok := f.Values["server.port"].(float64); ok && p > 0 {
				port = int(p)
			}
			return fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(host, strconv.Itoa(port)))
		}
	}
	return "https://127.0.0.1:8080"
}

func usage() {
	fmt.Println(`webkvm-cli — WebKVM Management CLI

Usage: webkvm-cli [OPTIONS] <COMMAND> [ARGS...]

Options:
  --server URL    WebKVM server URL (default: {DATA_DIR}/config.json autodetect,
                  then https://127.0.0.1:8080 or $WEBKVM_SERVER)
  --token TOKEN   API token or JWT (or $WEBKVM_TOKEN). Auto-detected on localhost!
  --insecure      Skip TLS certificate verification (also WEBKVM_INSECURE=1)
  --secure        Require TLS certificate verification (default)
  --json          Output raw JSON (ideal for jq and scripting)
  -h, --help      Show this help message

Authentication Commands:
  login [user] [pass]  Log in to remote server and save session token locally
  logout               Clear all locally saved session tokens

System Commands:
  status               Check server status & health
  info                 Show host system hardware & virtualization info
  restart              Restart WebKVM backend service
  updates list         List available host package updates
  updates refresh      Refresh package repositories
  updates upgrade [pkg...]  Upgrade all packages (or only the named ones)
  settings list        List all server settings and values
  settings get <key>   Get value of a setting
  settings set <k> <v> Update setting value
  settings reboot      Reboot the host machine
  audit list [--limit] View system audit log entries

Virtual Machine & Container Commands:
  vms list             List all VMs and Incus containers
  vms show <id>        Show full details of a VM/container
  vms create [flags]   Create a new VM or container (see below)
  vms start <id>       Start a VM/container
  vms stop <id>        Gracefully shutdown a VM/container
  vms forceoff <id>    Force power off (destroy) a VM/container
  vms reboot <id>      Reboot a VM/container
  vms suspend <id>     Suspend/freeze a VM/container
  vms resume <id>      Resume/unfreeze a VM/container
  vms delete <id> [--disks]  Delete a VM/container (add --disks to also erase its disk files)
  vms clone <id> [--name <n>] [--pool <p>] [--network <net>] [--linked]
                       Clone a VM/container (default name: the original plus -clone)
  vms autostart <id> <on|off>
  vms protect <id>     Refuse to delete this VM/container
  vms unprotect <id>   Allow deleting it again
  vms expire <id> <when>  Shut it down on a date: 2027-01-31, "2027-01-31 18:00", 72h, 30d or never
  vms snapshots <id>   List snapshots
  vms snapshot <id> create <name>
  vms snapshot <id> revert <sid>
  vms snapshot <id> delete <sid>

Image Hub Commands:
  images list          List all cloud base images and container images
  images cloud         List cloud base images (.qcow2)
  images containers    List Incus container images
  images pull-cloud <id>       Download cloud base image (e.g. ubuntu-24.04, alpine-3.24)
  images pull-container <ref>  Download container image (e.g. images:alpine/3.21)
  images delete-cloud <id>     Delete cached cloud base image
  images delete-container <fp> Delete cached container image

Storage Commands:
  storage pools        List storage pools
  storage volumes [p]  List disk volumes
  storage isos         List ISO images
  storage download-iso --url <url> --name <name> --pool <pool>
  storage pool-create <name> [--type dir|zfs|btrfs|lvm] [--purpose disk|iso|container|backup|template] [--path <path>]
  storage pool-delete <name>

Host Disk Commands ("disks" is shorthand for "host disks"):
  host disks list          List physical disks and partitions (size, fstype, mountpoints)
  host disks filesystems   List filesystems this host can format with (ext4/xfs/btrfs/f2fs)
  host disks probe <image> Inspect a disk image: format, size, whether it already has data [--deep]
  host disks wipe <disk>   Erase partition table + signatures [--yes to skip confirmation]
  host disks init --disk <path> --name <volume-name>
      [--mount <path>]                 Mount point (default: /mnt/<name>)
      [--fs ext4|xfs|btrfs|f2fs]       Filesystem for --mode format (default: ext4)
      [--mode format|mount]            format = partition+mkfs (DESTRUCTIVE); mount = keep data
      [--device <dev>]                 Exact partition to mount in --mode mount
      [--purpose disk|iso|container|backup|template]   Storage pool purpose (single value: one pool per purpose)
      [--subfolders isos,discos,contenedores,backups,plantillas]
      [--no-pool]                      Don't register a storage pool
      [--no-backup]                    Don't register backups/ as a backup target
      [--nofail false] [--automount false] [--ro]
      [--opts compress=zstd,noatime]   Extra mount options

Cloud-Init Snippets:
  snippets list        List all Cloud-Init recipes and snippets
  snippets show <id>   Display snippet details and YAML content
  snippets create --name <name> [--file <path>] [--type user-data] [--category custom]
  snippets delete <id> Delete a custom snippet

  ha deps check [--storage] [--json]
                       Cluster/HA packages on THIS node (read-only, no token needed)
  ha deps install [--storage] [--accept-experimental] [--yes] [--json]
                       Install them here as root; exit 10/11/12/13 explain what is left

Network Commands:
  networks list        List virtual networks and bridges
  networks show <name> Show network details
  networks create <name> [--kind isolated|nat|direct] [--cidr <cidr>] [--vlan-aware] [--iface <nic>] [--dhcp]
  networks start <name> | stop <name> | delete <name>
  networks leases <name>  List active DHCP leases on network

User & Token Commands:
  users list           List user accounts
  users create <user> <pass> [--role admin|operator|viewer]
  users update <user> [--password <p>] [--role <r>] [--email <e>] [--active <bool>]
  users delete <user>
  users export <user>  Print a local user account record with --json (root, cluster sync)
  users import         Import a user JSON record from stdin (admin, cluster sync)
  users sync-state     Count local account records and tombstones; print them with --json
  users apply          Merge a peer account snapshot from stdin (admin)
  users sync           Run one cluster user sync cycle now (admin)
  users sync-status    Show peer sync state, pending changes and conflicts (admin)
  users promote <user...>  Make these local accounts win sync conflicts (admin)
  tokens list          List API tokens
  tokens create <name> [--scope read,metrics,power,vms,backup] [--ttl <hours>]
                       Create new API token (without --scope it can do all its owner can)
  tokens revoke <id>   Revoke an API token by id (from 'tokens list --json')

Proxmox Migration Commands:
  pve list [--host <pve>]     List the guests of a Proxmox node (a node connected from the web UI is reused)
  pve import --vmid <id> [--host <pve>] [--type qemu|lxc] [--name <n>] [--pool <p>]
      [--network <net>] [--mode snapshot|stop] [--keep-mac] [--autostart] [--temp-dir <dir>]
  pve preflight --host <pve> --vmid <id> [--type qemu|lxc] [--node <n>] [--name <n>]
      [--pool <p>] [--network <net>] [--temp-dir <dir>]
                       Check space, tools, pool, name and network before migrating (exit 1 if any fails)
  pve discover         Scan the server's local network for Proxmox nodes

Backup Commands:
  backup targets       List backup storage targets
  backup run <target>  Start a backup now (name or ID of the target)
  backup prune <target>  Delete the old runs that its retention does not keep
  backup jobs          List backup history
  backup schedules     List scheduled backups
  backup decrypt <file> [output]
                       Decrypt an encrypted backup on this machine, without a server.
                       The passphrase is asked for, or read from WEBKVM_BACKUP_PASSPHRASE

Examples:
  webkvm-cli vms list
  webkvm-cli vms create --name dev-box --ram 2048 --vcpus 2 --disk 20 --image debian-12
  webkvm-cli vms create --name alpine-ct --ram 512 --vcpus 1 --type container --image images:alpine/3.21
  webkvm-cli images pull-cloud ubuntu-24.04
  webkvm-cli settings set terminal.idle_timeout_min 0
  webkvm-cli disks list
  webkvm-cli disks init --disk /dev/sdb --name fast-ssd --fs btrfs --opts compress=zstd
  webkvm-cli disks init --disk /dev/sdb --name recovered --mode mount
  webkvm-cli --json vms list | jq .`)
}

// origin identifies the HTTP endpoint by scheme, host and effective port.
func origin(u *url.URL) string {
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.String() // Preserve the case of IPv6 zone names.
	} else {
		host = strings.Map(func(r rune) rune {
			if r >= 'A' && r <= 'Z' {
				return r + ('a' - 'A')
			}
			return r
		}, host)
	}
	port := u.Port()
	switch {
	case host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https"):
		return ""
	case port != "":
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return ""
		}
		port = strconv.FormatUint(n, 10)
	case u.Scheme == "https":
		port = "443"
	default:
		port = "80"
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port)
}

func serverOrigin(server string) (string, error) {
	u, err := url.Parse(server)
	if err == nil && !u.ForceQuery && u.RawQuery == "" && u.Fragment == "" {
		if key := origin(u); key != "" {
			return key, nil
		}
	}
	return "", fmt.Errorf("server must be an HTTP or HTTPS base URL without user info, query, or fragment")
}

func tokenConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "webkvm"), nil
}

func tokenConfigPath(key string) (string, error) {
	dir, err := tokenConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tokens", fmt.Sprintf("%x", sha256.Sum256([]byte(key)))), nil
}

func clearCachedTokens() error {
	dir, err := tokenConfigDir()
	if err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(dir, "tokens")); err != nil {
		return err
	}
	// Clear the legacy unscoped token too, but never use it for authentication.
	if err := os.Remove(filepath.Join(dir, "token")); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func cacheToken(path, token string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".token-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.WriteString(token)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

// resolveToken implements the Zero-Token local resolution and fallback mechanism.
func resolveToken(server, tokenFlag string) string {
	if tokenFlag != "" {
		return tokenFlag
	}

	// 1. If connecting locally, check if local host jwt.key is available to generate admin JWT on the fly
	isLocal := false
	if u, err := url.Parse(server); err == nil {
		h := u.Hostname()
		if h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "" {
			isLocal = true
		} else if addrs, err := net.InterfaceAddrs(); err == nil {
			// The server may bind a specific LAN IP (config.json) — still
			// local if that address belongs to this machine.
			for _, a := range addrs {
				if ipn, ok := a.(*net.IPNet); ok && ipn.IP.String() == h {
					isLocal = true
					break
				}
			}
		}
	}

	if isLocal {
		dataDir := localDataDir()
		candidates := []string{
			filepath.Join(dataDir, "jwt.key"),
			"/opt/webkvm/jwt.key",
			"/etc/webkvm/jwt.key",
		}
		for _, path := range candidates {
			if data, err := os.ReadFile(path); err == nil {
				secret := strings.TrimSpace(string(data))
				if len(secret) >= 16 {
					adminEpoch := 0
					if uData, err := os.ReadFile(filepath.Join(filepath.Dir(path), "users.json")); err == nil {
						var userList []struct {
							Username     string `json:"username"`
							SessionEpoch int    `json:"session_epoch"`
						}
						if err := json.Unmarshal(uData, &userList); err == nil {
							for _, u := range userList {
								if u.Username == "admin" {
									adminEpoch = u.SessionEpoch
									break
								}
							}
						}
					}
					claims := jwt.MapClaims{
						"username": "admin",
						"role":     "admin",
						"iss":      "webkvm",
						"mcp":      false,
						"epoch":    adminEpoch,
						"exp":      time.Now().Add(2 * time.Hour).Unix(),
						"iat":      time.Now().Unix(),
					}
					t := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
					if signed, err := t.SignedString([]byte(secret)); err == nil {
						return signed
					}
				}
			}
		}
	}

	key, err := serverOrigin(server)
	if err != nil {
		return ""
	}
	path, err := tokenConfigPath(key)
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func runLogin(server string, insecure bool, args []string) error {
	key, err := serverOrigin(server)
	if err != nil {
		return err
	}
	cfgPath, err := tokenConfigPath(key)
	if err != nil {
		return err
	}
	username := ""
	password := ""

	if len(args) >= 1 {
		username = args[0]
	}
	if len(args) >= 2 {
		password = args[1]
	}

	reader := bufio.NewReader(os.Stdin)
	if username == "" {
		fmt.Print("Username: ")
		u, _ := reader.ReadString('\n')
		username = strings.TrimSpace(u)
	}

	if password == "" {
		fmt.Print("Password: ")
		if term.IsTerminal(int(os.Stdin.Fd())) {
			bytePassword, err := term.ReadPassword(int(os.Stdin.Fd()))
			if err != nil {
				return err
			}
			password = string(bytePassword)
			fmt.Println()
		} else {
			p, _ := reader.ReadString('\n')
			password = strings.TrimSpace(p)
		}
	}

	c := newClient(server, "", insecure)
	body := map[string]string{"username": username, "password": password}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", c.server+"/api/auth/login", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("login failed: %w", err)
	}
	defer resp.Body.Close()
	res, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("login failed (%s): %s", resp.Status, string(res))
	}

	var m map[string]any
	if err := decode(res, &m); err != nil {
		return err
	}

	token, _ := m["token"].(string)
	if token == "" {
		for _, cookie := range resp.Cookies() {
			if (cookie.Name == "webkvm_session" || cookie.Name == "webkvm_token") && cookie.Value != "" {
				token = cookie.Value
				break
			}
		}
	}
	if token == "" {
		if m["require_2fa"] == true {
			return fmt.Errorf("2FA is enabled for this account; please log in via Web UI or use an API token")
		}
		return fmt.Errorf("login response did not contain token: %s", string(res))
	}

	if err := cacheToken(cfgPath, token); err != nil {
		return fmt.Errorf("cache session: %w", err)
	}

	fmt.Printf("login successful as %q! Session cached to %s\n", username, cfgPath)
	return nil
}

// Reads answer in seconds. A change may answer when its work on a whole disk
// is done, hours later.
const (
	readTimeout   = 120 * time.Second
	changeTimeout = 24 * time.Hour
)

type client struct {
	server   string
	token    string
	http     *http.Client
	insecure bool
}

func newClient(server, token string, insecure bool) *client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &client{
		server:   server,
		token:    token,
		insecure: insecure,
		http: &http.Client{
			Timeout:   readTimeout,
			Transport: tr,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) == 0 {
					return fmt.Errorf("stopped after 10 redirects")
				}
				// Never downgrade an established TLS session to plaintext.
				if via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme == "http" {
					return fmt.Errorf("refusing redirect from HTTPS to HTTP")
				}
				// Redirects stay on the server the caller addressed, so a
				// cached session token is never presented to another origin.
				if key := origin(req.URL); key == "" || key != origin(via[0].URL) {
					return fmt.Errorf("refusing redirect to a different server origin")
				}
				if len(via) >= 10 {
					return fmt.Errorf("stopped after 10 redirects")
				}
				return nil
			},
		},
	}
}

func (c *client) do(method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.server+path, rd)
	if err != nil {
		return nil, err
	}
	if c.token != "" && !(method == http.MethodGet && path == "/api/health") {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := *c.http
	if method != http.MethodGet {
		hc.Timeout = changeTimeout
	}
	resp, err := hc.Do(req)
	if err != nil {
		// Issue #5: an HTTPS guess against a plain HTTP listener dies in
		// the TLS handshake. Only a client without credentials can retry
		// under a different scheme, which is a different origin.
		if c.token == "" && errors.Is(err, http.ErrSchemeMismatch) && strings.HasPrefix(c.server, "https://") {
			c.server = "http://" + strings.TrimPrefix(c.server, "https://")
			return c.do(method, path, body)
		}
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("%s %s: %s", method, path, msg)
	}
	return data, nil
}

// jobResult waits for the background job named in a 202 answer and returns
// what it produced.
func (c *client) jobResult(answer []byte) (json.RawMessage, error) {
	var started struct{ Job, ID string }
	err := json.Unmarshal(answer, &started)
	id := cmp.Or(started.Job, started.ID)
	if err != nil || id == "" {
		return nil, fmt.Errorf("unexpected answer: %s", answer)
	}
	for {
		data, err := c.get("/api/jobs/" + url.PathEscape(id))
		if err != nil {
			return nil, err
		}
		var job struct {
			Status string          `json:"status"`
			Error  string          `json:"error"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(data, &job); err != nil {
			return nil, err
		}
		switch job.Status {
		case "done":
			return job.Result, nil
		case "error", "cancelled":
			return nil, errors.New(cmp.Or(job.Error, "job "+job.Status))
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (c *client) get(path string) ([]byte, error)            { return c.do("GET", path, nil) }
func (c *client) post(path string, body any) ([]byte, error) { return c.do("POST", path, body) }
func (c *client) put(path string, body any) ([]byte, error)  { return c.do("PUT", path, body) }
func (c *client) del(path string) ([]byte, error)            { return c.do("DELETE", path, nil) }

// decode fails when an answer does not have the shape that a command expects,
// which would otherwise look like an empty list.
func decode(data []byte, v any) error {
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("unexpected answer from the server: %w", err)
	}
	return nil
}

// dash stands for an empty or missing field in a table.
func dash(v any) any {
	if v == nil || v == "" {
		return "-"
	}
	return v
}

func printRawJSON(data []byte) error {
	var out bytes.Buffer
	if err := json.Indent(&out, data, "", "  "); err != nil {
		fmt.Println(string(data))
		return nil
	}
	fmt.Println(out.String())
	return nil
}

func run(server, token string, insecure bool, cmd []string) error {
	c := newClient(server, token, insecure)

	switch cmd[0] {
	case "status":
		out, err := c.get("/api/health")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var m map[string]any
		if err := decode(out, &m); err != nil {
			return err
		}
		fmt.Printf("status=%s data_dir=%v libvirt=%v\n", m["status"], m["data_dir"], m["libvirt"])
		return nil

	case "info":
		out, err := c.get("/api/host")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var m map[string]any
		if err := decode(out, &m); err != nil {
			return err
		}
		ramGB := toInt(m["total_ram"]) / (1024 * 1024 * 1024)
		fmt.Printf("hostname=%v arch=%v cpu=%v cores=%v libvirt=%v qemu=%v ram=%d GiB\n",
			m["hostname"], m["architecture"], m["cpu_model"], m["cpu_cores"],
			m["libvirt_version"], m["qemu_version"], ramGB)
		return nil

	case "restart":
		if _, err := c.post("/api/system/restart", nil); err != nil {
			return err
		}
		fmt.Println("restart requested")
		return nil

	case "pve":
		return runPve(c, cmd, insecure)

	case "vms":
		return runVMs(c, cmd)

	case "images":
		return runImages(c, cmd)

	case "storage":
		return runStorage(c, cmd)

	// Physical host disks. "host disks ..." is the canonical form (it
	// mirrors the /api/host/disks route); "disks ..." is a shorthand
	// alias so the common case doesn't need the extra word.
	case "host":
		if len(cmd) < 2 {
			return fmt.Errorf("host requires a subcommand (disks)")
		}
		if cmd[1] != "disks" {
			return fmt.Errorf("unknown host subcommand %q (expected: disks)", cmd[1])
		}
		return runHostDisks(c, cmd[2:])

	case "disks":
		return runHostDisks(c, cmd[1:])

	case "networks":
		return runNetworks(c, cmd)

	case "settings":
		return runSettings(c, cmd)

	case "audit":
		return runAudit(c, cmd)

	case "users":
		return runUsers(c, cmd)

	case "tokens":
		return runTokens(c, cmd)

	case "backup":
		return runBackup(c, cmd)

	case "updates":
		return runUpdates(c, cmd)

	case "snippets":
		return runSnippets(c, cmd)

	case "firewall":
		return runFirewallCluster(cmd[1:])
	}

	return fmt.Errorf("unknown command %q", cmd[0])
}

func runVMs(c *client, cmd []string) error {
	if len(cmd) < 2 {
		return fmt.Errorf("vms requires a subcommand (list|show|create|start|stop|forceoff|reboot|suspend|resume|delete|clone|autostart|snapshots|snapshot)")
	}
	switch cmd[1] {
	case "list":
		out, err := c.get("/api/vms")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := json.Unmarshal(out, &arr); err != nil {
			return fmt.Errorf("vms list: %w", err)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tTYPE\tSTATE\tVCPU\tRAM\tDISK\tIP")
		for _, v := range arr {
			vmType := "kvm"
			if t, _ := v["type"].(string); t != "" {
				vmType = t
			}
			ip := "-"
			if s, _ := v["ip"].(string); s != "" {
				ip = s
			}
			fmt.Fprintf(w, "%v\t%v\t%v\t%v\t%d\t%d MB\t%d GB\t%s\n",
				v["id"], v["name"], vmType, v["state"], toInt(v["vcpus"]), toInt(v["ram_mb"]), toInt(v["disk_gb"]), ip)
		}
		return w.Flush()

	case "show":
		if len(cmd) < 3 {
			return fmt.Errorf("vms show requires a VM id")
		}
		out, err := c.get("/api/vms/" + cmd[2])
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var v map[string]any
		if err := json.Unmarshal(out, &v); err != nil {
			return fmt.Errorf("vms show: %w", err)
		}
		fmt.Printf("ID:          %v\n", v["id"])
		fmt.Printf("Name:        %v\n", v["name"])
		if t, _ := v["type"].(string); t != "" {
			fmt.Printf("Type:        %v\n", t)
		}
		fmt.Printf("State:       %v\n", v["state"])
		fmt.Printf("CPU:         %v vCPU\n", toInt(v["vcpus"]))
		fmt.Printf("RAM:         %v MB\n", toInt(v["ram_mb"]))
		fmt.Printf("Disk:        %v GB\n", toInt(v["disk_gb"]))
		if ip, _ := v["ip"].(string); ip != "" {
			fmt.Printf("IP:          %v\n", ip)
		}
		fmt.Printf("Autostart:   %v\n", v["autostart"])
		if on, _ := v["protected"].(bool); on {
			fmt.Println("Protected:   true (cannot be deleted)")
		}
		if at := toInt(v["expires_at"]); at > 0 {
			fmt.Printf("Expires:     %s\n", time.Unix(int64(at), 0).Format("2006-01-02 15:04 MST"))
		}
		if disks, ok := v["disks"].([]any); ok {
			fmt.Printf("Disks:       %d\n", len(disks))
			for _, d := range disks {
				// models.DiskInfo has no "dev" key — it's "target"
				// (vda, sda...); "dev" always evaluated to <nil>.
				dm, _ := d.(map[string]any)
				line := fmt.Sprintf("  - %v (%v", dm["target"], dm["name"])
				if dm["device"] == "cdrom" {
					line += ", cdrom"
				} else if sz := toInt(dm["size_gb"]); sz > 0 {
					line += fmt.Sprintf(", %d GB", sz)
				}
				if pool, _ := dm["pool"].(string); pool != "" {
					line += fmt.Sprintf(", pool: %v", pool)
				}
				fmt.Println(line + ")")
			}
		}
		if nets, ok := v["networks"].([]any); ok {
			fmt.Printf("Networks:    %d\n", len(nets))
			for _, n := range nets {
				nm, _ := n.(map[string]any)
				// models.NetIface.Network is only set for libvirt
				// "network" (NAT) interfaces; a "bridge" interface (the
				// common KVM case, e.g. vmbr0) leaves Network empty and
				// carries the bridge name in Source instead. Printing
				// Network unconditionally showed a blank value for
				// every bridged NIC.
				target, _ := nm["network"].(string)
				if target == "" {
					target, _ = nm["source"].(string)
				}
				fmt.Printf("  - %v (%v: %v)\n", nm["mac"], nm["type"], target)
			}
		}
		return nil

	case "create":
		flags, _ := parseFlags(cmd[2:])
		name := flags["name"]
		if name == "" {
			return fmt.Errorf("vms create requires --name <name>")
		}
		size := map[string]int64{"vcpus": 2, "ram": 2048, "disk": 20}
		for flag := range size {
			if v, ok := flags[flag]; ok {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil || n < 1 {
					return fmt.Errorf("--%s takes a whole number (ram in MB, disk in GB), not %q", flag, v)
				}
				size[flag] = n
			}
		}
		vmType := cmp.Or(flags["type"], "vm")
		// Containers take their image from a remote, as in images:alpine/3.21,
		// and VMs from the cloud images of this server, as in debian-13.
		image, baseImage := flags["image"], ""
		if vmType == "vm" && !strings.Contains(image, ":") {
			image, baseImage = "", image
		}
		reqBody := map[string]any{
			"name":          name,
			"type":          vmType,
			"vcpus":         size["vcpus"],
			"ram_mb":        size["ram"],
			"disk_gb":       size["disk"],
			"storage_pool":  flags["pool"],
			"network":       flags["network"],
			"image":         image,
			"base_image_id": baseImage,
			"iso":           flags["iso"],
		}

		if flags["user"] != "" || flags["password"] != "" || flags["ssh-key"] != "" || flags["hostname"] != "" {
			reqBody["cloud_init"] = map[string]any{
				"user":     flags["user"],
				"password": flags["password"],
				"ssh_key":  flags["ssh-key"],
				"hostname": flags["hostname"],
			}
		}

		out, err := c.post("/api/vms", reqBody)
		if err != nil {
			return fmt.Errorf("create instance: %w", err)
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var created map[string]any
		if err := decode(out, &created); err != nil {
			return err
		}
		// POST /api/vms only ever answers {id, name[, password,
		// password_warning]} (see CreateVM) — it never had a "state"
		// key, so this used to print "state: <nil>" on every single
		// successful create.
		fmt.Printf("instance %q created successfully (id: %v)\n", name, created["id"])
		if pw, ok := created["password"].(string); ok && pw != "" {
			fmt.Printf("password: %s\n", pw)
			if w, ok := created["password_warning"].(string); ok && w != "" {
				fmt.Println(w)
			}
		}
		return nil

	case "start", "stop", "forceoff", "reboot", "suspend", "resume":
		if len(cmd) < 3 {
			return fmt.Errorf("vms %s requires a VM id", cmd[1])
		}
		action := map[string]string{
			"start": "start", "stop": "shutdown", "forceoff": "forceoff",
			"reboot": "reboot", "suspend": "suspend", "resume": "resume",
		}[cmd[1]]
		if _, err := c.post("/api/vms/"+cmd[2]+"/"+action, nil); err != nil {
			return err
		}
		fmt.Printf("%s %s ok\n", cmd[1], cmd[2])
		return nil

	case "delete":
		if len(cmd) < 3 {
			return fmt.Errorf("vms delete requires a VM id")
		}
		// The API defaults to keeping disk files on a bare DELETE (a
		// deliberate data-loss guard — see DeleteVM/?disks=true in the
		// backend and the two-step confirmation in the web UI's
		// DeleteVmDialog). The CLI never exposed that flag, so every
		// "vms delete" left orphaned qcow2/cloud-init ISOs behind on
		// the pool with no way to ask for full cleanup in one command.
		flags, _ := parseFlags(cmd[3:])
		path := "/api/vms/" + cmd[2]
		if flags["disks"] == "true" {
			path += "?disks=true"
		}
		out, err := c.del(path)
		if err != nil {
			return err
		}
		fmt.Printf("deleted %s\n", cmd[2])
		if flags["disks"] == "true" {
			var res struct {
				DisksDeleted []string `json:"disks_deleted"`
				DisksKept    []string `json:"disks_kept"`
			}
			if json.Unmarshal(out, &res) == nil {
				if len(res.DisksDeleted) > 0 {
					fmt.Printf("disks deleted: %s\n", strings.Join(res.DisksDeleted, ", "))
				}
				if len(res.DisksKept) > 0 {
					fmt.Printf("disks kept (still in use or locked): %s\n", strings.Join(res.DisksKept, ", "))
				}
			}
		}
		return nil

	case "clone":
		if len(cmd) < 3 {
			return fmt.Errorf("vms clone requires a VM id")
		}
		flags, _ := parseFlags(cmd[3:])
		name := flags["name"]
		if name == "" {
			data, err := c.get("/api/vms/" + cmd[2])
			if err != nil {
				return err
			}
			var src struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(data, &src); err != nil {
				return err
			}
			name = src.Name + "-clone"
		}
		out, err := c.post("/api/vms/"+cmd[2]+"/clone", map[string]any{
			"name": name, "pool": flags["pool"], "network": flags["network"], "linked": flags["linked"] == "true",
		})
		if err != nil {
			return err
		}
		if out, err = c.jobResult(out); err != nil {
			return fmt.Errorf("clone failed: %w", err)
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var clone struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(out, &clone); err != nil {
			return fmt.Errorf("clone: %w", err)
		}
		fmt.Printf("cloned to %s (id: %s)\n", name, clone.ID)
		return nil

	case "protect", "unprotect":
		if len(cmd) < 3 {
			return fmt.Errorf("vms %s requires a VM id", cmd[1])
		}
		on := cmd[1] == "protect"
		if _, err := c.put("/api/vms/"+cmd[2]+"/meta", map[string]any{"protected": on}); err != nil {
			return err
		}
		fmt.Printf("deletion protection %s = %v\n", cmd[2], on)
		return nil

	case "expire":
		if len(cmd) < 4 {
			return fmt.Errorf("vms expire requires <id> <date|duration|never>")
		}
		at, err := parseExpiry(cmd[3], time.Now())
		if err != nil {
			return err
		}
		if _, err := c.put("/api/vms/"+cmd[2]+"/meta", map[string]any{"expires_at": at}); err != nil {
			return err
		}
		if at == 0 {
			fmt.Printf("%s no longer expires\n", cmd[2])
		} else {
			fmt.Printf("%s expires on %s\n", cmd[2], time.Unix(at, 0).Format("2006-01-02 15:04 MST"))
		}
		return nil

	case "autostart":
		if len(cmd) < 4 {
			return fmt.Errorf("vms autostart requires <id> <on|off>")
		}
		if cmd[3] != "on" && cmd[3] != "off" {
			return fmt.Errorf("vms autostart: %q is neither on nor off", cmd[3])
		}
		on := cmd[3] == "on"
		if _, err := c.post("/api/vms/"+cmd[2]+"/autostart", map[string]any{"enabled": on}); err != nil {
			return err
		}
		fmt.Printf("autostart %s = %v\n", cmd[2], on)
		return nil

	case "snapshots":
		if len(cmd) < 3 {
			return fmt.Errorf("vms snapshots requires a VM id")
		}
		out, err := c.get("/api/vms/" + cmd[2] + "/snapshots")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := json.Unmarshal(out, &arr); err != nil {
			return fmt.Errorf("snapshots: %w", err)
		}
		for _, s := range arr {
			fmt.Printf("%-36s %-16s parent=%v\n", s["id"], s["name"], s["parent_name"])
		}
		return nil

	case "snapshot":
		if len(cmd) < 4 {
			return fmt.Errorf("vms snapshot requires <id> <create|revert|delete> <name/sid>")
		}
		id := cmd[2]
		switch cmd[3] {
		case "create":
			name := ""
			if len(cmd) > 4 {
				name = cmd[4]
			}
			out, err := c.post("/api/vms/"+id+"/snapshots", map[string]any{"name": name})
			if err != nil {
				return err
			}
			if out, err = c.jobResult(out); err != nil {
				return fmt.Errorf("snapshot failed: %w", err)
			}
			if jsonOutput {
				return printRawJSON(out)
			}
			fmt.Println("snapshot created successfully")
			return nil
		case "revert":
			if len(cmd) < 5 {
				return fmt.Errorf("vms snapshot revert requires a snapshot id")
			}
			if _, err := c.post("/api/vms/"+id+"/snapshots/"+cmd[4]+"/revert", nil); err != nil {
				return err
			}
			fmt.Printf("reverted to %s\n", cmd[4])
			return nil
		case "delete":
			if len(cmd) < 5 {
				return fmt.Errorf("vms snapshot delete requires a snapshot id")
			}
			if _, err := c.del("/api/vms/" + id + "/snapshots/" + cmd[4]); err != nil {
				return err
			}
			fmt.Printf("deleted snapshot %s\n", cmd[4])
			return nil
		}
	}
	return fmt.Errorf("unknown vms subcommand %q", cmd[1])
}

func runImages(c *client, cmd []string) error {
	if len(cmd) < 2 {
		return fmt.Errorf("images requires a subcommand (list|cloud|containers|pull-cloud|pull-container|delete-cloud|delete-container)")
	}
	switch cmd[1] {
	case "list", "cloud":
		out, err := c.get("/api/images/cloud-base")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := decode(out, &arr); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tLOCAL CACHED\tSIZE")
		for _, img := range arr {
			// API field names (internal/api/image_hub.go CloudBaseImage):
			// is_cached / size_bytes — NOT is_local / size (those belong
			// to the unrelated Incus IncusImageItem shape below). Using
			// the wrong keys here always evaluated to "No" / "-" even
			// for images that were fully downloaded and cached on disk.
			local := "No"
			if img["is_cached"] == true {
				local = "Yes (Cached)"
			}
			sizeStr := "-"
			if sz := toInt(img["size_bytes"]); sz > 0 {
				sizeStr = fmt.Sprintf("%.1f MB", float64(sz)/(1024*1024))
			}
			fmt.Fprintf(w, "%v\t%v\t%v\t%v\n", img["id"], img["name"], local, sizeStr)
		}
		_ = w.Flush()
		if cmd[1] == "cloud" {
			return nil
		}
		fmt.Println()
		fallthrough

	case "containers":
		out, err := c.get("/api/vms/incus-images")
		if err != nil {
			return nil // Incus might be disabled
		}
		if jsonOutput && cmd[1] == "containers" {
			return printRawJSON(out)
		}
		// GET /api/vms/incus-images returns an ENVELOPE
		// ({images, host_arch, incus_enabled} — models.IncusImagesResponse),
		// not a bare array. Unmarshalling straight into []map[string]any
		// always failed silently (arr stays nil), so every cached
		// container image was hidden and the table printed empty even
		// when local images existed.
		var resp struct {
			Images []map[string]any `json:"images"`
		}
		if err := decode(out, &resp); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "REF\tLABEL\tLOCAL\tARCH")
		for _, img := range resp.Images {
			local := "Remote"
			if img["is_local"] == true {
				local = "Local Cache"
			}
			fmt.Fprintf(w, "%v\t%v\t%v\t%v\n", img["ref"], img["label"], local, img["arch"])
		}
		return w.Flush()

	case "pull-cloud":
		if len(cmd) < 3 {
			return fmt.Errorf("images pull-cloud requires image id (e.g. ubuntu-24.04, alpine-3.24)")
		}
		out, err := c.post("/api/images/cloud-base/pull", map[string]string{"id": cmd[2]})
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res map[string]any
		if err := decode(out, &res); err != nil {
			return err
		}
		fmt.Printf("download started: job_id=%v\n", res["job_id"])
		return nil

	case "pull-container":
		if len(cmd) < 3 {
			return fmt.Errorf("images pull-container requires image ref (e.g. images:alpine/3.21)")
		}
		out, err := c.post("/api/images/containers/pull", map[string]string{"ref": cmd[2]})
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res map[string]any
		if err := decode(out, &res); err != nil {
			return err
		}
		fmt.Printf("pull started: job_id=%v\n", res["job_id"])
		return nil

	case "delete-cloud":
		if len(cmd) < 3 {
			return fmt.Errorf("images delete-cloud requires image id")
		}
		if _, err := c.del("/api/images/cloud-base/" + cmd[2]); err != nil {
			return err
		}
		fmt.Printf("deleted cloud image %s\n", cmd[2])
		return nil

	case "delete-container":
		if len(cmd) < 3 {
			return fmt.Errorf("images delete-container requires fingerprint")
		}
		if _, err := c.del("/api/images/containers/" + cmd[2]); err != nil {
			return err
		}
		fmt.Printf("deleted container image %s\n", cmd[2])
		return nil
	}

	return fmt.Errorf("unknown images subcommand %q", cmd[1])
}

func runStorage(c *client, cmd []string) error {
	if len(cmd) < 2 {
		return fmt.Errorf("storage requires a subcommand (pools|pool-create|pool-retag|pool-delete|volumes|isos|download-iso)")
	}
	switch cmd[1] {
	case "pools":
		out, err := c.get("/api/storage/pools")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := decode(out, &arr); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tTYPE\tPURPOSE\tSTATE\tAVAILABLE\tPATH")
		for _, p := range arr {
			avail := toInt(p["available"]) / (1024 * 1024 * 1024)
			fmt.Fprintf(w, "%v\t%v\t%v\t%v\t%d GiB\t%v\n", p["name"], p["type"], p["purpose"], p["state"], avail, p["path"])
		}
		return w.Flush()

	case "volumes":
		pool := ""
		if len(cmd) > 2 {
			pool = cmd[2]
		}
		url := "/api/storage/volumes"
		if pool != "" {
			url += "?pool=" + pool
		}
		out, err := c.get(url)
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := decode(out, &arr); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tPOOL\tFORMAT\tCAPACITY\tPATH")
		for _, v := range arr {
			gb := toInt(v["capacity"]) / (1024 * 1024 * 1024)
			fmt.Fprintf(w, "%v\t%v\t%v\t%d GiB\t%v\n", v["name"], v["pool"], v["format"], gb, v["path"])
		}
		return w.Flush()

	case "isos":
		out, err := c.get("/api/storage/isos")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := decode(out, &arr); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tPOOL\tSIZE")
		for _, iso := range arr {
			mb := toInt(iso["size"]) / (1024 * 1024)
			fmt.Fprintf(w, "%v\t%v\t%d MiB\n", iso["name"], iso["pool"], mb)
		}
		return w.Flush()

	case "download-iso":
		flags, _ := parseFlags(cmd[2:])
		url := flags["url"]
		name := flags["name"]
		pool := flags["pool"]
		if url == "" || name == "" {
			return fmt.Errorf("storage download-iso requires --url <url> --name <name> [--pool <pool>]")
		}
		out, err := c.post("/api/storage/download-iso", map[string]string{
			"url":  url,
			"name": name,
			"pool": pool,
		})
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res map[string]any
		if err := decode(out, &res); err != nil {
			return err
		}
		fmt.Printf("ISO download started: job_id=%v\n", res["job_id"])
		return nil

	case "pool-create":
		flags, args := parseFlags(cmd[2:])
		name := ""
		if len(args) > 0 {
			name = args[0]
		}
		if name == "" {
			name = flags["name"]
		}
		if name == "" {
			return fmt.Errorf("storage pool-create requires a pool name: webkvm-cli storage pool-create <name> [--type dir|zfs|btrfs|lvm] [--purpose disk|iso|container|backup|template] [--path <path>]")
		}
		poolType := flags["type"]
		if poolType == "" {
			poolType = "dir"
		}
		purpose := flags["purpose"]
		if purpose == "" {
			purpose = "disk"
		}
		reqBody := map[string]string{
			"name":    name,
			"type":    poolType,
			"purpose": purpose,
			"path":    flags["path"],
		}
		out, err := c.post("/api/storage/pools", reqBody)
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("storage pool %q created successfully\n", name)
		return nil

	case "pool-retag":
		// Retagging writes pool-purposes.json only: no data moves and
		// the pool keeps running. The server refuses the change when
		// the pool already holds files the new purpose would hide.
		flags, args := parseFlags(cmd[2:])
		name := ""
		if len(args) > 0 {
			name = args[0]
		}
		if name == "" {
			name = flags["name"]
		}
		purpose := flags["purpose"]
		if name == "" || purpose == "" {
			return fmt.Errorf("storage pool-retag requires a pool name and a purpose: webkvm-cli storage pool-retag <name> --purpose disk|iso|container|backup|template")
		}
		out, err := c.put("/api/storage/pools/"+url.PathEscape(name),
			map[string]string{"purpose": purpose})
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("storage pool %q retagged as %q\n", name, purpose)
		return nil

	case "pool-delete":
		if len(cmd) < 3 {
			return fmt.Errorf("storage pool-delete requires a pool name: webkvm-cli storage pool-delete <name>")
		}
		name := cmd[2]
		out, err := c.del("/api/storage/pools/" + url.PathEscape(name))
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("storage pool %q deleted successfully\n", name)
		return nil
	}

	return fmt.Errorf("unknown storage subcommand %q", cmd[1])
}

func runNetworks(c *client, cmd []string) error {
	if len(cmd) < 2 {
		return fmt.Errorf("networks requires a subcommand (list|show|create|start|stop|delete|leases)")
	}
	switch cmd[1] {
	case "list":
		out, err := c.get("/api/networks")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := decode(out, &arr); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tFORWARD\tCIDR\tVLAN\tACTIVE\tAUTOSTART")
		for _, n := range arr {
			vlan := "no"
			if va, ok := n["vlan_aware"].(bool); ok && va {
				vlan = "yes"
			}
			fmt.Fprintf(w, "%v\t%v\t%v\t%v\t%v\t%v\n", n["name"], n["forward"], n["cidr"], vlan, n["active"], n["autostart"])
		}
		return w.Flush()

	case "show":
		if len(cmd) < 3 {
			return fmt.Errorf("networks show requires a network id")
		}
		out, err := c.get("/api/networks")
		if err != nil {
			return err
		}
		var arr []map[string]any
		if err := decode(out, &arr); err != nil {
			return err
		}
		want := cmd[2]
		for _, n := range arr {
			if n["name"] == want {
				if jsonOutput {
					b, _ := json.Marshal(n)
					return printRawJSON(b)
				}
				fmt.Printf("Name:       %v\n", n["name"])
				fmt.Printf("Forward:    %v\n", n["forward"])
				fmt.Printf("CIDR:       %v\n", dash(n["cidr"]))
				fmt.Printf("Gateway:    %v\n", dash(n["gateway"]))
				fmt.Printf("DHCP:       %v\n", n["dhcp"] == true)
				fmt.Printf("VLAN-Aware: %v\n", n["vlan_aware"] == true)
				fmt.Printf("Active:     %v\n", n["active"])
				fmt.Printf("Autostart:  %v\n", n["autostart"])
				return nil
			}
		}
		return fmt.Errorf("network %q not found", want)

	case "create":
		if len(cmd) < 3 {
			return fmt.Errorf("networks create requires a network name (e.g. webkvm-cli networks create br-lan --kind isolated)")
		}
		name := cmd[2]
		kind := "isolated"
		cidr := ""
		iface := ""
		vlanAware := false
		dhcp := false
		autostart := true

		for i := 3; i < len(cmd); i++ {
			switch cmd[i] {
			case "--kind":
				if i+1 < len(cmd) {
					kind = cmd[i+1]
					i++
				}
			case "--cidr":
				if i+1 < len(cmd) {
					cidr = cmd[i+1]
					i++
				}
			case "--iface", "--interface":
				if i+1 < len(cmd) {
					iface = cmd[i+1]
					i++
				}
			case "--vlan-aware":
				vlanAware = true
			case "--dhcp":
				dhcp = true
			case "--no-autostart":
				autostart = false
			}
		}

		res, err := c.post("/api/networks", map[string]any{
			"name":       name,
			"kind":       kind,
			"cidr":       cidr,
			"interface":  iface,
			"vlan_aware": vlanAware,
			"dhcp":       dhcp,
			"autostart":  autostart,
		})
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(res)
		}
		fmt.Printf("created network %s (kind=%s, vlan_aware=%v)\n", name, kind, vlanAware)
		return nil

	case "start", "stop":
		if len(cmd) < 3 {
			return fmt.Errorf("networks %s requires a network id", cmd[1])
		}
		if _, err := c.post("/api/networks/"+cmd[2]+"/"+cmd[1], nil); err != nil {
			return err
		}
		fmt.Printf("%s %s ok\n", cmd[1], cmd[2])
		return nil

	case "delete":
		if len(cmd) < 3 {
			return fmt.Errorf("networks delete requires a network id")
		}
		if _, err := c.del("/api/networks/" + cmd[2]); err != nil {
			return err
		}
		fmt.Printf("deleted network %s\n", cmd[2])
		return nil

	case "leases":
		if len(cmd) < 3 {
			return fmt.Errorf("networks leases requires network name")
		}
		out, err := c.get("/api/networks/" + cmd[2] + "/leases")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := decode(out, &arr); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "IP\tMAC\tHOSTNAME\tEXPIRY")
		for _, l := range arr {
			expiry := l["expiry"]
			if expiry == "0001-01-01T00:00:00Z" { // does not expire
				expiry = nil
			}
			fmt.Fprintf(w, "%v\t%v\t%v\t%v\n", l["ip"], dash(l["mac"]), dash(l["hostname"]), dash(expiry))
		}
		return w.Flush()
	}

	return fmt.Errorf("unknown networks subcommand %q", cmd[1])
}

// settingValue reads raw as the type that the server expects for the setting.
func (c *client) settingValue(key, raw string) (any, error) {
	data, err := c.get("/api/settings/schema")
	if err != nil {
		return nil, err
	}
	var res struct {
		Schema struct {
			Fields []struct {
				Key  string `json:"key"`
				Type string `json:"type"`
			} `json:"fields"`
		} `json:"schema"`
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	for _, f := range res.Schema.Fields {
		if f.Key != key {
			continue
		}
		var val any = raw
		switch f.Type {
		case "bool":
			val, err = strconv.ParseBool(raw)
		case "int":
			val, err = strconv.ParseInt(raw, 10, 64)
		case "list":
			val = strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' })
		case "json":
			err = json.Unmarshal([]byte(raw), &val)
		}
		if err != nil {
			return nil, fmt.Errorf("%s takes a value of type %s: %w", key, f.Type, err)
		}
		return val, nil
	}
	return nil, fmt.Errorf("unknown setting %q", key)
}

func runSettings(c *client, cmd []string) error {
	if len(cmd) < 2 {
		return fmt.Errorf("settings requires a subcommand (list|get|set|reboot)")
	}
	switch cmd[1] {
	case "list":
		out, err := c.get("/api/settings")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res struct {
			Values map[string]any `json:"values"`
		}
		if err := decode(out, &res); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "KEY\tVALUE")
		for _, k := range slices.Sorted(maps.Keys(res.Values)) {
			fmt.Fprintf(w, "%v\t%v\n", k, res.Values[k])
		}
		return w.Flush()

	case "get":
		if len(cmd) < 3 {
			return fmt.Errorf("settings get requires a key")
		}
		out, err := c.get("/api/settings")
		if err != nil {
			return err
		}
		var res struct {
			Values map[string]any `json:"values"`
		}
		if err := decode(out, &res); err != nil {
			return err
		}
		if v, ok := res.Values[cmd[2]]; ok {
			if jsonOutput {
				b, _ := json.Marshal(v)
				fmt.Println(string(b))
				return nil
			}
			fmt.Printf("%v: %v\n", cmd[2], v)
			return nil
		}
		return fmt.Errorf("setting %q not found", cmd[2])

	case "set":
		if len(cmd) < 4 {
			return fmt.Errorf("settings set requires <key> <value>")
		}
		key := cmd[2]
		val, err := c.settingValue(key, cmd[3])
		if err != nil {
			return err
		}
		out, err := c.put("/api/settings", map[string]any{"values": map[string]any{key: val}})
		if err != nil {
			return err
		}
		// A value that the server rejects comes in a 200 answer.
		var res struct {
			Failed         map[string]string `json:"failed"`
			PendingRestart []string          `json:"pending_restart"`
		}
		if err := json.Unmarshal(out, &res); err != nil {
			return fmt.Errorf("settings: %w", err)
		}
		for field, reason := range res.Failed {
			return fmt.Errorf("%s was not changed: %s: %s", key, field, reason)
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("setting %s = %v updated successfully\n", key, val)
		if slices.Contains(res.PendingRestart, key) {
			fmt.Println("it takes effect after a restart: webkvm-cli restart")
		}
		return nil

	case "reboot":
		if _, err := c.post("/api/host/reboot", nil); err != nil {
			return err
		}
		fmt.Println("host reboot initiated")
		return nil
	}
	return fmt.Errorf("unknown settings subcommand %q", cmd[1])
}

func runUpdates(c *client, cmd []string) error {
	if len(cmd) < 2 {
		return fmt.Errorf("updates requires a subcommand (list|refresh|upgrade)")
	}
	switch cmd[1] {
	case "list":
		out, err := c.get("/api/host/updates")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res struct {
			Total          int  `json:"total"`
			SecurityCount  int  `json:"security_count"`
			RebootRequired bool `json:"reboot_required"`
		}
		if err := decode(out, &res); err != nil {
			return err
		}
		fmt.Printf("updates=%d security=%d reboot_required=%v\n", res.Total, res.SecurityCount, res.RebootRequired)
		return nil

	case "refresh":
		if _, err := c.post("/api/host/updates/refresh", nil); err != nil {
			return err
		}
		fmt.Println("repositories refreshed")
		return nil

	case "upgrade":
		var body any
		if len(cmd) > 2 {
			body = map[string]any{"packages": cmd[2:]}
		}
		out, err := c.post("/api/host/updates/upgrade", body)
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var job struct {
			ID string `json:"id"`
		}
		if err := decode(out, &job); err != nil {
			return err
		}
		fmt.Printf("upgrade started (job %s)\n", job.ID)
		return nil
	}
	return fmt.Errorf("unknown updates subcommand %q", cmd[1])
}

func runAudit(c *client, cmd []string) error {
	limit := 20
	flags, _ := parseFlags(cmd[1:])
	if l, ok := flags["limit"]; ok {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = n
		}
	}
	out, err := c.get(fmt.Sprintf("/api/audit?limit=%d", limit))
	if err != nil {
		return err
	}
	if jsonOutput {
		return printRawJSON(out)
	}
	var res struct {
		Entries []map[string]any `json:"entries"`
		Total   int              `json:"total"`
	}
	if err := decode(out, &res); err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TIME\tUSER\tROLE\tACTION\tRESOURCE\tIP")
	for _, e := range res.Entries {
		fmt.Fprintf(w, "%v\t%v\t%v\t%v\t%v\t%v\n", e["time"], e["user"], e["role"], e["action"], e["resource"], e["ip"])
	}
	return w.Flush()
}

func runUsers(c *client, cmd []string) error {
	if len(cmd) < 2 {
		return fmt.Errorf("users requires a subcommand (list|create|update|delete|export|import)")
	}
	switch cmd[1] {
	case "list":
		out, err := c.get("/api/users")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := decode(out, &arr); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "USERNAME\tROLE\tACTIVE\tEMAIL")
		for _, u := range arr {
			fmt.Fprintf(w, "%v\t%v\t%v\t%v\n", u["username"], u["role"], u["active"], dash(u["email"]))
		}
		return w.Flush()

	case "create":
		if len(cmd) < 4 {
			return fmt.Errorf("users create requires <username> <password> [--role <r>]")
		}
		flags, _ := parseFlags(cmd[4:])
		role := flags["role"]
		if role == "" {
			role = "operator"
		}
		out, err := c.post("/api/users", map[string]any{
			"username": cmd[2],
			"password": cmd[3],
			"role":     role,
			"email":    flags["email"],
		})
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("user %s created ok\n", cmd[2])
		return nil

	case "update":
		if len(cmd) < 3 {
			return fmt.Errorf("users update requires <username> [--password <p>] [--role <r>] [--email <e>] [--active <bool>]")
		}
		flags, _ := parseFlags(cmd[3:])
		body := map[string]any{}
		if v := flags["password"]; v != "" {
			body["password"] = v
		}
		if v := flags["role"]; v != "" {
			body["role"] = v
		}
		if v := flags["email"]; v != "" {
			body["email"] = v
		}
		if v := flags["active"]; v == "true" || v == "false" {
			body["active"] = v == "true"
		}
		if len(body) == 0 {
			return fmt.Errorf("users update requires at least one of --password, --role, --email, --active")
		}
		out, err := c.put("/api/users/"+url.PathEscape(cmd[2]), body)
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("user %s updated ok\n", cmd[2])
		return nil

	case "delete":
		if len(cmd) < 3 {
			return fmt.Errorf("users delete requires a username")
		}
		if _, err := c.del("/api/users/" + cmd[2]); err != nil {
			return err
		}
		fmt.Printf("deleted user %s\n", cmd[2])
		return nil

	case "export":
		if len(cmd) < 3 {
			return fmt.Errorf("users export requires a username")
		}
		data, err := os.ReadFile(filepath.Join(localDataDir(), "users.json"))
		if err != nil {
			return fmt.Errorf("read local users.json: %w", err)
		}
		var raw []json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			return fmt.Errorf("parse local users.json: %w", err)
		}
		for _, entry := range raw {
			var probe struct {
				Username string `json:"username"`
				Deleted  bool   `json:"deleted"`
			}
			if json.Unmarshal(entry, &probe) != nil || probe.Deleted {
				continue
			}
			if probe.Username != cmd[2] {
				continue
			}
			if jsonOutput {
				return printRawJSON(entry)
			}
			fmt.Printf("user %s exported (use --json for the full record)\n", cmd[2])
			return nil
		}
		return fmt.Errorf("user %q not found on this node", cmd[2])

	case "import":
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		var body map[string]any
		if err := json.Unmarshal(data, &body); err != nil {
			return fmt.Errorf("invalid user JSON: %w", err)
		}
		out, err := c.post("/api/users/import", json.RawMessage(data))
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("user %v imported\n", body["username"])
		return nil

	case "sync-state":
		dir := localDataDir()
		var combined []json.RawMessage
		if data, err := os.ReadFile(filepath.Join(dir, "users.json")); err == nil {
			var raw []json.RawMessage
			if err := json.Unmarshal(data, &raw); err != nil {
				return fmt.Errorf("parse local users.json: %w", err)
			}
			combined = append(combined, raw...)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("read local users.json: %w", err)
		}
		if data, err := os.ReadFile(filepath.Join(dir, "users-tombstones.json")); err == nil {
			var raw []json.RawMessage
			if err := json.Unmarshal(data, &raw); err != nil {
				return fmt.Errorf("parse local users-tombstones.json: %w", err)
			}
			combined = append(combined, raw...)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("read local users-tombstones.json: %w", err)
		}
		if combined == nil {
			combined = []json.RawMessage{}
		}
		if jsonOutput {
			out, err := json.Marshal(combined)
			if err != nil {
				return err
			}
			return printRawJSON(out)
		}
		var active, deleted int
		for _, entry := range combined {
			var probe struct {
				Deleted bool `json:"deleted"`
			}
			if json.Unmarshal(entry, &probe) == nil {
				if probe.Deleted {
					deleted++
				} else {
					active++
				}
			}
		}
		fmt.Printf("users=%d tombstones=%d\n", active, deleted)
		return nil

	case "apply":
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 4<<20))
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		var records []json.RawMessage
		if err := json.Unmarshal(data, &records); err != nil {
			return fmt.Errorf("invalid user snapshot JSON: %w", err)
		}
		out, err := c.post("/api/users/sync", json.RawMessage(data))
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Println("user snapshot applied")
		return nil

	case "sync":
		out, err := c.post("/api/users/sync/now", nil)
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Println("user sync requested")
		return nil

	case "sync-status":
		out, err := c.get("/api/users/sync/status")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var st struct {
			LastRun         string   `json:"last_run"`
			Pending         bool     `json:"pending"`
			UpgradeRequired []string `json:"upgrade_required"`
			Conflicts       []string `json:"conflicts"`
			TeamConflicts   []string `json:"team_conflicts"`
			Peers           []struct {
				Node    string `json:"node"`
				Status  string `json:"status"`
				Code    string `json:"code"`
				Error   string `json:"error"`
				Pending bool   `json:"pending"`
			} `json:"peers"`
		}
		if err := json.Unmarshal(out, &st); err != nil {
			return fmt.Errorf("parse sync status: %w", err)
		}
		fmt.Printf("last_run=%s pending=%t peers=%d\n", st.LastRun, st.Pending, len(st.Peers))
		for _, p := range st.Peers {
			fmt.Printf("  %s status=%s code=%s pending=%t error=%s\n", p.Node, p.Status, p.Code, p.Pending, p.Error)
		}
		if len(st.UpgradeRequired) > 0 {
			fmt.Printf("upgrade_required=%s\n", strings.Join(st.UpgradeRequired, ","))
		}
		if len(st.Conflicts)+len(st.TeamConflicts) > 0 {
			fmt.Printf("conflicts=%s team_conflicts=%s\n", strings.Join(st.Conflicts, ","), strings.Join(st.TeamConflicts, ","))
		}
		return nil

	case "promote":
		if len(cmd) < 3 {
			return fmt.Errorf("users promote requires at least one username")
		}
		out, err := c.post("/api/users/sync/promote", map[string]any{"usernames": cmd[2:]})
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("promoted %d local account(s)\n", len(cmd[2:]))
		return nil
	}
	return fmt.Errorf("unknown users subcommand %q", cmd[1])
}

// runHostDisks implements the physical-disk management commands that
// mirror the /api/host/disks* routes used by the Storage > Host Disks
// page. cmd is already stripped of the "host disks" / "disks" prefix,
// so cmd[0] is the subcommand.
func runHostDisks(c *client, cmd []string) error {
	if len(cmd) < 1 {
		return fmt.Errorf("disks requires a subcommand (list|filesystems|wipe|init|unmount)")
	}
	switch cmd[0] {
	case "list":
		out, err := c.get("/api/host/disks")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := json.Unmarshal(out, &arr); err != nil {
			return fmt.Errorf("disks list: %w", err)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "PATH\tSIZE\tTYPE\tFSTYPE\tROLE\tMODEL\tMOUNTPOINTS")
		for _, d := range arr {
			printDiskRow(w, d, false)
			for _, rawChild := range asSlice(d["children"]) {
				child, ok := rawChild.(map[string]any)
				if !ok {
					continue
				}
				printDiskRow(w, child, true)
			}
		}
		return w.Flush()

	case "probe":
		flags, pos := parseFlags(cmd[1:])
		src := ""
		if len(pos) > 0 {
			src = pos[0]
		}
		if src == "" {
			src = flags["source"]
		}
		if src == "" {
			return fmt.Errorf("disks probe requires a disk image path: webkvm-cli disks probe <path> [--deep]")
		}
		_, deep := flags["deep"]
		out, err := c.post("/api/storage/probe-disk", map[string]any{"path": src, "deep": deep})
		if deep && err == nil {
			out, err = c.jobResult(out)
		}
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res map[string]any
		if err := json.Unmarshal(out, &res); err != nil {
			return fmt.Errorf("disks probe: %w", err)
		}
		hasData := "no"
		if b, _ := res["has_data"].(bool); b {
			hasData = "yes"
		}
		fmt.Printf("Path:        %v\n", res["path"])
		fmt.Printf("Format:      %v\n", res["format"])
		fmt.Printf("VirtualSize: %v bytes\n", toInt(res["virtual_size"]))
		fmt.Printf("Allocated:   %v bytes\n", toInt(res["allocated"]))
		fmt.Printf("HasData:     %s\n", hasData)
		if bf, _ := res["backing_file"].(string); bf != "" {
			fmt.Printf("BackingFile: %s\n", bf)
		}
		if osn, _ := res["os"].(string); osn != "" {
			fmt.Printf("OS:          %s\n", osn)
		}
		if w, _ := res["warning"].(string); w != "" {
			fmt.Printf("Warning:     %s\n", w)
		}
		return nil

	case "filesystems", "fs":
		out, err := c.get("/api/host/disks/filesystems")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := json.Unmarshal(out, &arr); err != nil {
			return fmt.Errorf("disks filesystems: %w", err)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tLABEL\tAVAILABLE")
		for _, fs := range arr {
			avail := "no"
			if b, _ := fs["available"].(bool); b {
				avail = "yes"
			}
			fmt.Fprintf(w, "%v\t%v\t%s\n", fs["id"], fs["label"], avail)
		}
		return w.Flush()

	case "wipe":
		flags, pos := parseFlags(cmd[1:])
		disk := ""
		if len(pos) > 0 {
			disk = pos[0]
		}
		if disk == "" {
			disk = flags["disk"]
		}
		if disk == "" {
			return fmt.Errorf("disks wipe requires a disk path: webkvm-cli disks wipe /dev/sdb [--yes]")
		}
		// Destructive: require an explicit confirmation unless --yes.
		// The backend refuses to wipe a mounted disk, but a wipe of an
		// unmounted data disk is still irreversible.
		if flags["yes"] != "true" && flags["force"] != "true" {
			fmt.Printf("This ERASES the partition table and all filesystem signatures on %s.\n", disk)
			fmt.Printf("Type the disk path again to confirm: ")
			reader := bufio.NewReader(os.Stdin)
			answer, _ := reader.ReadString('\n')
			if strings.TrimSpace(answer) != disk {
				return fmt.Errorf("confirmation did not match; aborted")
			}
		}
		out, err := c.post("/api/host/disks/wipe", map[string]string{"disk_path": disk})
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("disk %s wiped\n", disk)
		return nil

	case "unmount", "umount":
		flags, pos := parseFlags(cmd[1:])
		target := ""
		if len(pos) > 0 {
			target = pos[0]
		}
		if target == "" {
			target = flags["path"]
		}
		if target == "" {
			target = flags["mount"]
		}
		if target == "" {
			return fmt.Errorf("disks unmount requires a disk path or mount point: webkvm-cli disks unmount <device|mount_point>")
		}
		body := map[string]string{}
		if strings.HasPrefix(target, "/dev/") {
			body["path"] = target
		} else {
			body["mount_point"] = target
		}
		out, err := c.post("/api/host/disks/unmount", body)
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("unmounted: %s\n", target)
		return nil

	case "init":
		flags, _ := parseFlags(cmd[1:])
		disk := flags["disk"]
		name := flags["name"]
		if disk == "" || name == "" {
			return fmt.Errorf("disks init requires --disk <path> --name <volume-name>\n" +
				"  optional: --mount <path> --fs <ext4|xfs|btrfs|f2fs> --mode <format|mount> --device <dev>\n" +
				"            --purpose <disk|iso|container|backup|template> --subfolders <isos,discos,contenedores,backups,plantillas>\n" +
				"            --no-pool --no-backup --nofail --automount --ro --opts <csv>")
		}
		mode := flags["mode"]
		if mode == "" {
			mode = "format"
		}
		body := map[string]any{
			"disk_path":   disk,
			"volume_name": name,
			"mode":        mode,
			// Default to registering a pool (matches the UI); --no-pool opts out.
			"create_pool": flags["no-pool"] != "true",
			// Boot-resilience defaults mirror the Storage dialog: a data
			// disk must never stall the host's boot.
			"nofail":    flags["nofail"] != "false",
			"automount": flags["automount"] != "false",
			"read_only": flags["ro"] == "true",
		}
		if v := flags["mount"]; v != "" {
			body["mount_point"] = v
		}
		if v := flags["fs"]; v != "" && mode == "format" {
			body["filesystem"] = v
		}
		if v := flags["device"]; v != "" {
			body["device"] = v
		}
		if v := flags["purpose"]; v != "" {
			body["pool_purpose"] = v
		}
		subfolders := splitCSV(flags["subfolders"])
		if len(subfolders) > 0 {
			body["subfolders"] = subfolders
			body["register_backup_target"] = flags["no-backup"] != "true" && containsStr(subfolders, "backups")
		}
		if opts := splitCSV(flags["opts"]); len(opts) > 0 {
			body["mount_options"] = opts
		}
		out, err := c.post("/api/host/disks/initialize-directory", body)
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res map[string]any
		if err := decode(out, &res); err != nil {
			return err
		}
		fmt.Printf("disk %v initialized: device=%v fs=%v mounted at %v (mode=%v)\n",
			res["disk"], res["device"], res["filesystem"], res["mount_point"], res["mode"])
		if pools, ok := res["pools"].([]any); ok && len(pools) > 0 {
			names := make([]string, 0, len(pools))
			for _, p := range pools {
				if m, ok := p.(map[string]any); ok {
					names = append(names, fmt.Sprintf("%v(%v)", m["name"], m["status"]))
				}
			}
			fmt.Printf("pools: %s\n", strings.Join(names, ", "))
		}
		return nil
	}
	return fmt.Errorf("unknown disks subcommand %q (expected: list|filesystems|wipe|init)", cmd[0])
}

// printDiskRow renders one lsblk-style row. Children (partitions) are
// indented so the disk/partition hierarchy stays readable in a flat table.
func printDiskRow(w *tabwriter.Writer, d map[string]any, child bool) {
	path, _ := d["path"].(string)
	if child {
		path = "  └─ " + path
	}
	role := "data"
	if b, _ := d["is_system"].(bool); b {
		role = "SYSTEM"
	}
	mounts := strings.Join(toStrings(d["mountpoints"]), ",")
	if mounts == "" {
		mounts = "-"
	}
	fmt.Fprintf(w, "%s\t%v\t%v\t%v\t%s\t%v\t%s\n",
		path, dashIfEmpty(d["size_human"]), dashIfEmpty(d["type"]), dashIfEmpty(d["fstype"]),
		role, dashIfEmpty(d["model"]), mounts)
}

func dashIfEmpty(v any) string {
	s, _ := v.(string)
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func toStrings(v any) []string {
	var out []string
	for _, item := range asSlice(v) {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// splitCSV parses a comma-separated flag value into a trimmed,
// empty-free slice ("a, b ,," -> ["a","b"]).
func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" || s == "true" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func runTokens(c *client, cmd []string) error {
	if len(cmd) < 2 {
		return fmt.Errorf("tokens requires a subcommand (list|create)")
	}
	switch cmd[1] {
	case "list":
		out, err := c.get("/api/tokens")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res struct {
			Tokens []tokens.Token `json:"tokens"`
		}
		if err := json.Unmarshal(out, &res); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tPREFIX\tSCOPE\tEXPIRES\tLAST USED")
		for _, t := range res.Tokens {
			scope, used := "full", "never"
			if len(t.Scopes) > 0 {
				scope = strings.Join(t.Scopes, ",")
			}
			if !t.LastUsedAt.IsZero() {
				used = t.LastUsedAt.Format(time.RFC3339)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Name, t.Prefix, scope, t.ExpiresAt.Format(time.RFC3339), used)
		}
		return w.Flush()

	case "create":
		if len(cmd) < 3 {
			return fmt.Errorf("tokens create requires a name")
		}
		flags, pos := parseFlags(cmd[2:])
		if len(pos) != 1 {
			return fmt.Errorf("tokens create requires a name")
		}
		body := map[string]any{"name": pos[0]}
		if raw := flags["scope"]; raw != "" {
			scopes, err := tokens.NormalizeScopes(strings.Split(raw, ","))
			if err != nil {
				return err
			}
			body["scopes"] = scopes
		}
		if raw := flags["ttl"]; raw != "" {
			hours, err := strconv.Atoi(raw)
			if err != nil || hours < 1 {
				return fmt.Errorf("--ttl must be a number of hours")
			}
			body["ttl_hours"] = hours
		}
		out, err := c.post("/api/tokens", body)
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res struct {
			Plain string `json:"plain"`
		}
		if err := json.Unmarshal(out, &res); err != nil {
			return err
		}
		fmt.Printf("token created (it is not shown again): %s\n", res.Plain)
		return nil

	case "revoke":
		if len(cmd) < 3 {
			return fmt.Errorf("tokens revoke requires a token id (see 'webkvm-cli tokens list')")
		}
		id := cmd[2]
		out, err := c.del("/api/tokens/" + url.PathEscape(id))
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("token %s revoked\n", id)
		return nil
	}
	return fmt.Errorf("unknown tokens subcommand %q", cmd[1])
}

// decryptBackup turns an encrypted archive into the plain one, for recovery on
// a machine without WebKVM.
func decryptBackup(args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return fmt.Errorf("usage: webkvm-cli backup decrypt <file> [output]")
	}
	src := args[0]
	dst := filepath.Join(filepath.Dir(src), "decrypted-"+filepath.Base(src))
	if len(args) == 2 {
		dst = args[1]
	}
	passphrase := os.Getenv("WEBKVM_BACKUP_PASSPHRASE")
	if passphrase == "" {
		fmt.Fprint(os.Stderr, "Passphrase: ")
		if term.IsTerminal(int(os.Stdin.Fd())) {
			b, err := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(os.Stderr)
			if err != nil {
				return err
			}
			passphrase = string(b)
		} else {
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			passphrase = strings.TrimRight(line, "\r\n")
		}
	}
	if err := backupcrypt.DecryptFile(src, dst, passphrase); err != nil {
		return err
	}
	fmt.Println("decrypted to", dst)
	return nil
}

type backupTarget struct {
	ID, Name, Type, Path, Repository, Host, Bucket string
	SourceDir                                      string `json:"source_dir"`
	Enabled                                        bool
}

func (t backupTarget) location() string {
	switch {
	case t.Repository != "":
		return t.Repository
	case t.Bucket != "":
		return strings.TrimSuffix(t.Bucket+"/"+t.Path, "/")
	case t.Host != "":
		return t.Host + ":" + cmp.Or(t.SourceDir, t.Path)
	}
	return t.Path
}

func (c *client) backupTargets() ([]backupTarget, error) {
	out, err := c.get("/api/backup/targets")
	if err != nil {
		return nil, err
	}
	var res struct{ Targets []backupTarget }
	err = decode(out, &res)
	return res.Targets, err
}

func (c *client) backupTargetNames() (map[string]string, error) {
	targets, err := c.backupTargets()
	names := map[string]string{}
	for _, t := range targets {
		names[t.ID] = t.Name
	}
	return names, err
}

// backupTargetID finds a target by its ID or by its name.
func (c *client) backupTargetID(target string) (string, error) {
	targets, err := c.backupTargets()
	if err != nil {
		return "", err
	}
	var named []string
	for _, t := range targets {
		if t.ID == target {
			return t.ID, nil
		}
		if t.Name == target {
			named = append(named, t.ID)
		}
	}
	switch len(named) {
	case 0:
		return "", fmt.Errorf("there is no backup target called %q", target)
	case 1:
		return named[0], nil
	}
	return "", fmt.Errorf("several backup targets are called %q; use an ID: %s", target, strings.Join(named, ", "))
}

func runBackup(c *client, cmd []string) error {
	if len(cmd) < 2 {
		return fmt.Errorf("backup requires a subcommand (targets|run|prune|jobs|schedules|decrypt)")
	}
	switch cmd[1] {
	case "decrypt":
		return decryptBackup(cmd[2:])

	case "targets":
		out, err := c.get("/api/backup/targets")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		targets, err := c.backupTargets()
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tTYPE\tLOCATION\tENABLED")
		for _, t := range targets {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%v\n", t.ID, t.Name, t.Type, t.location(), t.Enabled)
		}
		return w.Flush()

	case "run", "prune":
		if len(cmd) < 3 {
			return fmt.Errorf("backup %s requires the name or ID of a target", cmd[1])
		}
		id, err := c.backupTargetID(cmd[2])
		if err != nil {
			return err
		}
		out, err := c.post("/api/backup/targets/"+url.PathEscape(id)+"/"+cmd[1], nil)
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res struct {
			Removed int
			Job     struct{ ID string }
		}
		if err := decode(out, &res); err != nil {
			return err
		}
		if cmd[1] == "prune" {
			fmt.Printf("Retention applied on %s: %d old runs removed.\n", cmd[2], res.Removed)
		} else {
			fmt.Printf("backup job %s started; follow it with: webkvm-cli backup jobs\n", res.Job.ID)
		}
		return nil

	case "jobs":
		out, err := c.get("/api/backup/jobs")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res struct {
			Jobs []struct {
				ID, Status, Error string
				TargetID          string    `json:"target_id"`
				StartedAt         time.Time `json:"started_at"`
				Size              int64
			}
		}
		if err := decode(out, &res); err != nil {
			return err
		}
		names, err := c.backupTargetNames()
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tTARGET\tSTATUS\tSTARTED\tSIZE\tERROR")
		for _, j := range res.Jobs {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d MiB\t%s\n", j.ID, cmp.Or(names[j.TargetID], j.TargetID),
				j.Status, j.StartedAt.Format("2006-01-02 15:04 MST"), j.Size>>20, j.Error)
		}
		return w.Flush()

	case "schedules":
		out, err := c.get("/api/backup/schedules")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var res struct {
			Schedules []struct {
				ID, Name, Cron string
				TargetID       string `json:"target_id"`
				Enabled        bool
				LastStatus     string `json:"last_status"`
			}
		}
		if err := decode(out, &res); err != nil {
			return err
		}
		names, err := c.backupTargetNames()
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tTARGET\tCRON\tENABLED\tLAST")
		for _, sc := range res.Schedules {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%v\t%s\n", sc.ID, sc.Name, cmp.Or(names[sc.TargetID], sc.TargetID),
				sc.Cron, sc.Enabled, cmp.Or(sc.LastStatus, "-"))
		}
		return w.Flush()
	}
	return fmt.Errorf("unknown backup subcommand %q", cmd[1])
}

func runSnippets(c *client, cmd []string) error {
	if len(cmd) < 2 {
		return fmt.Errorf("snippets requires a subcommand (list|show|create|delete)")
	}
	switch cmd[1] {
	case "list":
		out, err := c.get("/api/cloudinit/snippets")
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var arr []map[string]any
		if err := decode(out, &arr); err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tCATEGORY\tTYPE\tPRESET")
		for _, s := range arr {
			isPreset := "Custom"
			if s["is_preset"] == true {
				isPreset = "Preset ✓"
			}
			cat, _ := s["category"].(string)
			if cat == "" {
				cat = "general"
			}
			fmt.Fprintf(w, "%v\t%v\t%v\t%v\t%v\n", s["id"], s["name"], cat, s["type"], isPreset)
		}
		return w.Flush()

	case "show":
		if len(cmd) < 3 {
			return fmt.Errorf("snippets show requires a snippet id: webkvm-cli snippets show <id>")
		}
		id := cmd[2]
		out, err := c.get("/api/cloudinit/snippets/" + url.PathEscape(id))
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var s map[string]any
		if err := decode(out, &s); err != nil {
			return err
		}
		fmt.Printf("ID:          %v\n", s["id"])
		fmt.Printf("Name:        %v\n", s["name"])
		fmt.Printf("Category:    %v\n", s["category"])
		fmt.Printf("Type:        %v\n", s["type"])
		fmt.Printf("Is Preset:   %v\n", s["is_preset"])
		fmt.Printf("Description: %v\n", dash(s["description"]))
		fmt.Println("--- YAML Content ---")
		fmt.Println(s["content"])
		return nil

	case "create":
		flags, _ := parseFlags(cmd[2:])
		name := flags["name"]
		filePath := flags["file"]
		if name == "" {
			return fmt.Errorf("snippets create requires --name <name>: webkvm-cli snippets create --name <name> [--file <path>] [--type user-data] [--category custom]")
		}
		content := "#cloud-config\n"
		if filePath != "" {
			b, err := os.ReadFile(filePath)
			if err != nil {
				return fmt.Errorf("read file: %w", err)
			}
			content = string(b)
		}
		snType := flags["type"]
		if snType == "" {
			snType = "user-data"
		}
		cat := flags["category"]
		if cat == "" {
			cat = "custom"
		}
		desc := flags["desc"]
		body := map[string]string{
			"name":        name,
			"description": desc,
			"category":    cat,
			"type":        snType,
			"content":     content,
		}
		out, err := c.post("/api/cloudinit/snippets", body)
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		var created map[string]any
		if err := decode(out, &created); err != nil {
			return err
		}
		fmt.Printf("snippet %q created successfully (id=%v)\n", name, created["id"])
		return nil

	case "delete":
		if len(cmd) < 3 {
			return fmt.Errorf("snippets delete requires a snippet id: webkvm-cli snippets delete <id>")
		}
		id := cmd[2]
		out, err := c.del("/api/cloudinit/snippets/" + url.PathEscape(id))
		if err != nil {
			return err
		}
		if jsonOutput {
			return printRawJSON(out)
		}
		fmt.Printf("snippet %q deleted successfully\n", id)
		return nil
	}
	return fmt.Errorf("unknown snippets subcommand %q", cmd[1])
}

func isBoolFlag(f string) bool {
	switch f {
	case "deep", "yes", "force", "no-pool", "no-backup", "ro", "json", "insecure", "secure", "help", "h", "enabled",
		"keep-mac", "autostart", "insecure-host-key", "linked":
		return true
	default:
		return false
	}
}

func parseFlags(args []string) (map[string]string, []string) {
	flags := map[string]string{}
	var pos []string
	for i := 0; i < len(args); i++ {
		if strings.HasPrefix(args[i], "--") {
			key := strings.TrimPrefix(args[i], "--")
			if eq := strings.Index(key, "="); eq != -1 {
				flags[key[:eq]] = key[eq+1:]
			} else if isBoolFlag(key) {
				if i+1 < len(args) && (args[i+1] == "true" || args[i+1] == "false") {
					flags[key] = args[i+1]
					i++
				} else {
					flags[key] = "true"
				}
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
				flags[key] = args[i+1]
				i++
			} else {
				flags[key] = "true"
			}
		} else {
			pos = append(pos, args[i])
		}
	}
	return flags, pos
}

func toInt(v any) int64 {
	if v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

// parseExpiry turns a date (local time), a duration (72h, 30d) or "never"
// into unix seconds; 0 means no expiry.
func parseExpiry(s string, now time.Time) (int64, error) {
	if s == "never" || s == "off" {
		return 0, nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 {
			return now.AddDate(0, 0, n).Unix(), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(d).Unix(), nil
	}
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			return t.Unix(), nil
		}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Unix(), nil
	}
	return 0, fmt.Errorf("invalid expiry %q: use 2027-01-31, \"2027-01-31 18:00\", 72h, 30d or never", s)
}

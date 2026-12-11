package pve

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Provisioning turns "here is the node's root password" into a working
// connection: the node trusts WebKVM's cluster key, WebKVM trusts the node's
// host key, and a least-privilege API token exists. Everything is idempotent,
// and Deprovision removes exactly what was created.

const (
	provisionRole  = "WebKVMMigrate"
	provisionUser  = "webkvm-migrate@pve"
	provisionToken = "migrate"
	provisionPrivs = "VM.Audit VM.Backup Datastore.Audit Datastore.AllocateSpace Sys.Audit"
)

// HostFingerprint is what the operator has to confirm once.
type HostFingerprint struct {
	KeyType    string `json:"key_type"`
	SHA256     string `json:"sha256"`
	KnownHosts string `json:"known_hosts"`
}

// Probe connects with the password, without trusting the host key yet, reports
// the fingerprint that arrived and checks that the host really is a Proxmox
// node.
func Probe(ctx context.Context, host string, port int, password string) (HostFingerprint, string, error) {
	if strings.TrimSpace(password) == "" {
		return HostFingerprint{}, "", errors.New("the root password is required")
	}
	var presented ssh.PublicKey
	runner := &SSHRunner{
		User: "root", Host: host, Port: port, Password: password,
		// The whole point of this step is to learn the key; nothing is
		// trusted until the operator confirms the fingerprint.
		InsecureHostKey: true,
	}
	runner.onHostKey = func(_ string, _ net.Addr, key ssh.PublicKey) {
		if presented == nil {
			presented = key
		}
	}
	// One connection, one command: every password login is an attempt the
	// node's fail2ban can count.
	out, err := runner.RunScript(ctx, "pveversion 2>/dev/null | head -n1 || echo NOT_PROXMOX\n")
	if presented == nil {
		if err != nil {
			return HostFingerprint{}, "", err
		}
		return HostFingerprint{}, "", errors.New("the node did not present a host key")
	}
	version := strings.TrimSpace(out)
	if strings.Contains(version, "NOT_PROXMOX") || version == "" {
		return HostFingerprint{}, "", errors.New("this host is not a Proxmox VE node (pveversion failed)")
	}
	if !strings.Contains(version, "pve-manager") && !strings.Contains(version, "pveversion") {
		return HostFingerprint{}, "", fmt.Errorf("this host does not look like Proxmox VE: %q", snippet([]byte(version)))
	}
	fp := HostFingerprint{
		KeyType:    presented.Type(),
		SHA256:     ssh.FingerprintSHA256(presented),
		KnownHosts: knownHostsLine(host, port, presented),
	}
	return fp, version, nil
}

// ProvisionOptions describe one node to prepare.
type ProvisionOptions struct {
	Host        string
	Port        int // API port, 8006 by default
	Password    string
	Fingerprint HostFingerprint // the one the operator confirmed
	SSHPort     int
	KnownHosts  string // known_hosts file to pin the node in
	ClusterKey  string // private key WebKVM will use
	ClusterPub  string // its public key, authorised on the node
}

// Provision prepares the node and returns a connection ready to migrate with.
func Provision(ctx context.Context, opts ProvisionOptions) (Connection, error) {
	if opts.Fingerprint.KnownHosts == "" {
		return Connection{}, errors.New("the host key must be confirmed first")
	}
	sshPort := opts.SSHPort
	if sshPort == 0 {
		sshPort = 22
	}
	runner := &SSHRunner{
		User: "root", Host: opts.Host, Port: sshPort, Password: opts.Password,
	}
	// Pin during this very connection: the key that arrives must be the one
	// the operator just confirmed.
	parts := strings.SplitN(strings.TrimSpace(opts.Fingerprint.KnownHosts), " ", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
		return Connection{}, errors.New("the node fingerprint is malformed; add the node again")
	}
	pinned := strings.TrimSpace(parts[1])
	runner.onHostKey = func(_ string, _ net.Addr, key ssh.PublicKey) {
		got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
		if subtle.ConstantTimeCompare([]byte(got), []byte(pinned)) != 1 {
			runner.hostKeyMismatch = true
		}
	}
	runner.InsecureHostKey = true

	pub := strings.TrimSpace(opts.ClusterPub)
	if pub == "" {
		return Connection{}, errors.New("the cluster public key is missing")
	}
	// 1. Authorise the cluster key for root, only if it is not there yet.
	authScript := fmt.Sprintf(`set -euo pipefail
mkdir -p /root/.ssh && chmod 700 /root/.ssh
touch /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys
key=%s
grep -qF "$key" /root/.ssh/authorized_keys || printf '%%s\n' "$key" >> /root/.ssh/authorized_keys
`, shellQuote(pub))
	// 2. Least-privilege role, user and token. `|| true` keeps it idempotent.
	provScript := fmt.Sprintf(`set -euo pipefail
pveum role add %[1]s -privs %[2]s >/dev/null 2>&1 || pveum role modify %[1]s -privs %[2]s >/dev/null
pveum user add %[3]s --comment "WebKVM migration" >/dev/null 2>&1 || true
pveum user token remove %[3]s %[4]s >/dev/null 2>&1 || true
pveum acl modify / --users %[3]s --roles %[1]s --propagate 1 >/dev/null
pveum acl modify /vms --users %[3]s --roles %[1]s --propagate 1 >/dev/null
pveum user token add %[3]s %[4]s --privsep 0 --output-format json
`, provisionRole, shellQuote(provisionPrivs), shellQuote(provisionUser), provisionToken)
	// Everything the node needs to change, over a single connection.
	outs, err := runner.RunAll(ctx,
		"pveversion >/dev/null 2>&1\n",
		authScript,
		provScript,
	)
	if runner.hostKeyMismatch {
		return Connection{}, errors.New("the node presented a different host key than the one you confirmed")
	}
	if err != nil {
		return Connection{}, fmt.Errorf("preparing the node: %w", err)
	}
	secret, err := tokenSecretFromOutput(outs[2])
	if err != nil {
		return Connection{}, err
	}

	// 3. Pin the node's host key so the migration authenticates it.
	if err := pinKnownHosts(opts.KnownHosts, opts.Fingerprint.KnownHosts); err != nil {
		return Connection{}, fmt.Errorf("pinning the host key: %w", err)
	}

	// 4. Prove the key works without the password.
	keyRunner := &SSHRunner{
		User: "root", Host: opts.Host, Port: sshPort,
		KeyPath: opts.ClusterKey, KnownHostsPath: opts.KnownHosts,
	}
	if _, err := keyRunner.RunScript(ctx, "pveversion >/dev/null 2>&1\n"); err != nil {
		return Connection{}, fmt.Errorf("the WebKVM key cannot log in after provisioning: %w", err)
	}

	apiPort := opts.Port
	if apiPort == 0 {
		apiPort = 8006
	}
	cert, err := TLSCertFingerprint(ctx, opts.Host, apiPort)
	if err != nil {
		return Connection{}, err
	}
	api, err := NewAPIClient(opts.Host, apiPort, provisionUser+"!"+provisionToken, secret, true)
	if err != nil {
		return Connection{}, err
	}
	api.TrustCert(cert)
	if _, err := api.ListGuests(ctx); err != nil {
		return Connection{}, fmt.Errorf("the new token cannot read the inventory: %w", err)
	}

	return Connection{
		Host:        opts.Host,
		Port:        apiPort,
		SSHPort:     sshPort,
		TokenID:     provisionUser + "!" + provisionToken,
		TokenSecret: secret,
		Fingerprint: opts.Fingerprint.SHA256,
		TLSCert:     cert,
		ConnectedAt: time.Now().UTC(),
	}, nil
}

// Deprovision removes what Provision created on the node: the token, the
// user, the role and the cluster key it authorised for root.
func Deprovision(ctx context.Context, conn Connection, sshRunner *SSHRunner, clusterPub string) error {
	if _, err := sshRunner.RunScript(ctx, deprovisionScript(clusterPub)); err != nil {
		return fmt.Errorf("removing the credentials on the node: %w", err)
	}
	return nil
}

// deprovisionScript is separate so a test can assert exactly what it removes.
func deprovisionScript(clusterPub string) string {
	return fmt.Sprintf(`set -u
pveum user token remove %[1]s %[2]s >/dev/null 2>&1 || true
pveum acl delete / --users %[1]s --roles %[3]s >/dev/null 2>&1 || true
pveum acl delete /vms --users %[1]s --roles %[3]s >/dev/null 2>&1 || true
pveum user delete %[1]s >/dev/null 2>&1 || true
pveum role delete %[3]s >/dev/null 2>&1 || true
key=%[4]s
if [ -n "$key" ] && [ -f /root/.ssh/authorized_keys ]; then
  grep -vF "$key" /root/.ssh/authorized_keys > /root/.ssh/authorized_keys.webkvm || true
  cat /root/.ssh/authorized_keys.webkvm > /root/.ssh/authorized_keys
  rm -f /root/.ssh/authorized_keys.webkvm
fi
printf 'deprovisioned\n'
`, shellQuote(provisionUser), provisionToken, provisionRole, shellQuote(strings.TrimSpace(clusterPub)))
}

// tokenSecretFromOutput finds the token value in `pveum ... --output-format
// json` output, tolerating the table decoration around it.
func tokenSecretFromOutput(out string) (string, error) {
	start := strings.Index(out, "{")
	end := strings.LastIndex(out, "}")
	if start >= 0 && end > start {
		var payload struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal([]byte(out[start:end+1]), &payload); err == nil && payload.Value != "" {
			return payload.Value, nil
		}
	}
	return "", fmt.Errorf("could not read the token from pveum output: %s", snippet([]byte(out)))
}

// pinKnownHosts adds a line to the known_hosts file, replacing any previous
// entry for that host so a reinstalled node does not keep a stale key.
// knownHostsLine writes the host the way ssh reads it back: a non-default
// port has to be bracketed, or the key is filed under the bare host and every
// handshake to host:port fails as unknown.
func knownHostsLine(host string, port int, key ssh.PublicKey) string {
	addr := host
	if port != 22 {
		// ssh stores a non-default port as [host]:port, IPv4 included.
		addr = "[" + host + "]:" + strconv.Itoa(port)
	}
	return addr + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

func pinKnownHosts(path, line string) error {
	if path == "" {
		return errors.New("no known_hosts path")
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return errors.New("malformed known_hosts line")
	}
	host := fields[0]
	var kept bytes.Buffer
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, l := range strings.Split(string(raw), "\n") {
			if l == "" || strings.HasPrefix(strings.TrimSpace(l), host+" ") {
				continue
			}
			kept.WriteString(l + "\n")
		}
	}
	kept.WriteString(strings.TrimSpace(line) + "\n")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, kept.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Connection is a prepared node. The token is stored with 0600 permissions so
// a restart does not force the operator to connect again.
type Connection struct {
	Host        string    `json:"host"`
	Port        int       `json:"port"`
	SSHPort     int       `json:"ssh_port"`
	TokenID     string    `json:"token_id"`
	TokenSecret string    `json:"token_secret"`
	Fingerprint string    `json:"fingerprint"` // SSH host key
	TLSCert     string    `json:"tls_cert"`    // SHA-256 of the API certificate
	SSHKeyPath  string    `json:"ssh_key_path,omitempty"`
	ConnectedAt time.Time `json:"connected_at"`
	// Password only exists while a node is being provisioned; it is never
	// written to disk.
	Password string `json:"-"`
}

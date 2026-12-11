package pve

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// APIClient talks to the Proxmox VE REST API with an API token. It is the
// metadata half of the migration: listing, configuration, driving vzdump and
// following the task. The bytes move over SSH (see SSHRunner).
type APIClient struct {
	Host        string // hostname or IP, no scheme
	Port        int    // 8006 by default
	TokenID     string // user@realm!tokenid
	TokenSecret string
	Insecure    bool // accept the node's self-signed certificate
	HTTP        *http.Client
}

// NewAPIClient validates the connection parameters and returns a client.
func NewAPIClient(host string, port int, tokenID, tokenSecret string, insecure bool) (*APIClient, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, errors.New("proxmox host is required")
	}
	if strings.ContainsAny(host, " /\\") || strings.Contains(host, "://") {
		return nil, fmt.Errorf("invalid proxmox host %q: give a hostname or IP, not a URL", host)
	}
	if port == 0 {
		port = 8006
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid port %d", port)
	}
	tokenID = strings.TrimSpace(tokenID)
	if !strings.Contains(tokenID, "!") || strings.ContainsAny(tokenID, " \t\r\n") {
		return nil, errors.New("token id must have the form user@realm!tokenname")
	}
	if strings.TrimSpace(tokenSecret) == "" {
		return nil, errors.New("token secret is required")
	}
	c := &APIClient{Host: host, Port: port, TokenID: tokenID, TokenSecret: strings.TrimSpace(tokenSecret), Insecure: insecure}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // Proxmox ships a self-signed cert by default
	}
	c.HTTP = &http.Client{Transport: tr, Timeout: 30 * time.Second}
	return c, nil
}

func (c *APIClient) baseURL() string {
	return "https://" + net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) + "/api2/json"
}

// do performs one authenticated request and unwraps the {"data": ...} envelope.
func (c *APIClient) do(ctx context.Context, method, path string, form url.Values, out any) error {
	u := c.baseURL() + path
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "PVEAPIToken="+c.TokenID+"="+c.TokenSecret)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("proxmox unreachable: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("proxmox rejected the token (HTTP %d): check the token id, the secret and its permissions", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("proxmox returned HTTP %d: %s", resp.StatusCode, snippet(raw))
	}
	if out == nil {
		return nil
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("unexpected proxmox response: %w", err)
	}
	if len(env.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("unexpected proxmox payload: %w", err)
	}
	return nil
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// ListGuests returns every QEMU guest and container the token can see, with
// its snapshot count. A snapshot listing that fails leaves the count at zero
// rather than failing the whole inventory.
func (c *APIClient) ListGuests(ctx context.Context) ([]Guest, error) {
	var rows []struct {
		ID      string `json:"id"`
		VMID    int    `json:"vmid"`
		Name    string `json:"name"`
		Node    string `json:"node"`
		Status  string `json:"status"`
		Type    string `json:"type"`
		MaxCPU  int    `json:"maxcpu"`
		MaxMem  int64  `json:"maxmem"`
		MaxDisk int64  `json:"maxdisk"`
		Tags    string `json:"tags"`
	}
	if err := c.do(ctx, http.MethodGet, "/cluster/resources?type=vm", nil, &rows); err != nil {
		return nil, err
	}
	out := make([]Guest, 0, len(rows))
	for _, r := range rows {
		gt := TypeQEMU
		if r.Type == "lxc" {
			gt = TypeLXC
		} else if r.Type != "qemu" {
			continue
		}
		g := Guest{
			VMID:     r.VMID,
			Name:     r.Name,
			Type:     gt,
			Node:     r.Node,
			Status:   r.Status,
			VCPUs:    r.MaxCPU,
			MemoryMB: int(r.MaxMem / (1 << 20)),
			DisksGB:  r.MaxDisk / (1 << 30),
		}
		if g.Name == "" {
			g.Name = fmt.Sprintf("%s%d", string(gt), r.VMID)
		}
		if snaps, serr := c.GuestSnapshots(ctx, r.Node, gt, r.VMID); serr == nil {
			g.Snapshots = len(snaps)
			if len(snaps) > 0 {
				g.SnapshotNames = snaps
			}
		}
		out = append(out, g)
	}
	return out, nil
}

// GuestSnapshots returns the non-"current" snapshot names of one guest.
func (c *APIClient) GuestSnapshots(ctx context.Context, node string, kind GuestType, vmid int) ([]string, error) {
	var snaps []struct {
		Name string `json:"name"`
	}
	path := fmt.Sprintf("/nodes/%s/%s/%d/snapshot", url.PathEscape(node), string(kind), vmid)
	if err := c.do(ctx, http.MethodGet, path, nil, &snaps); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(snaps))
	for _, s := range snaps {
		if s.Name != "" && s.Name != "current" {
			names = append(names, s.Name)
		}
	}
	return names, nil
}

// QEMUConfig returns the guest configuration as a flat string map. The API
// returns numbers and booleans as JSON scalars, so they are normalised here.
func (c *APIClient) QEMUConfig(ctx context.Context, node string, vmid int) (map[string]string, error) {
	path := fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(node), vmid)
	var raw map[string]json.RawMessage
	if err := c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[k] = scalarString(v)
	}
	return out, nil
}

// LXCConfig returns a container configuration as a flat string map.
func (c *APIClient) LXCConfig(ctx context.Context, node string, vmid int) (map[string]string, error) {
	path := fmt.Sprintf("/nodes/%s/lxc/%d/config", url.PathEscape(node), vmid)
	var raw map[string]json.RawMessage
	if err := c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[k] = scalarString(v)
	}
	return out, nil
}

func scalarString(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String()
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return strconv.FormatBool(b)
	}
	return strings.TrimSpace(string(raw))
}

// TrustCert enables certificate pinning: instead of validating the chain (a
// Proxmox node ships a self-signed certificate) the peer certificate must be
// byte-for-byte the one seen when the node was provisioned.
func (c *APIClient) TrustCert(sha256Hex string) {
	sha256Hex = strings.ReplaceAll(strings.TrimSpace(sha256Hex), ":", "")
	if sha256Hex == "" {
		return
	}
	want, err := hex.DecodeString(sha256Hex)
	if err != nil || len(want) != sha256.Size {
		return
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // replaced by the pin check below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("the node presented no certificate")
			}
			got := sha256.Sum256(raw[0])
			if subtle.ConstantTimeCompare(got[:], want) != 1 {
				return errors.New("the Proxmox certificate changed since it was connected; reconnect the node to pin the new one")
			}
			return nil
		},
	}}
	c.HTTP.Transport = tr
}

// TLSCertFingerprint returns the SHA-256 of the certificate the node presents
// on its API port, as lowercase hex.
func TLSCertFingerprint(ctx context.Context, host string, port int) (string, error) {
	if port == 0 {
		port = 8006
	}
	d := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true}, NetDialer: &net.Dialer{Timeout: 10 * time.Second}}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return "", fmt.Errorf("the API port %d is unreachable: %w", port, err)
	}
	defer conn.Close()
	state := conn.(*tls.Conn).ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return "", errors.New("the node presented no certificate")
	}
	sum := sha256.Sum256(state.PeerCertificates[0].Raw)
	return hex.EncodeToString(sum[:]), nil
}

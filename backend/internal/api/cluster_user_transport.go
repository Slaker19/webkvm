package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"webkvm/internal/models"
	"webkvm/internal/nodes"
	"webkvm/internal/teams"
)

// These helpers replicate user state over the already-trusted cluster SSH
// connection, without depending on a matching webkvm-cli version installed on
// the peer. During a rolling upgrade a node may still run an older release.

const remoteUsersStateScript = `d="${DATA_DIR:-}"
if [ -z "$d" ]; then
  d=$(systemctl show webkvm -p Environment --value 2>/dev/null | tr ' ' '\n' | sed -n 's/^DATA_DIR=//p' | head -1)
fi
[ -n "$d" ] || d=/opt/webkvm
printf '%s\n' "$d"
if [ -f "$d/users.json" ]; then base64 "$d/users.json" | tr -d '\n'; fi
printf '\n'
if [ -f "$d/users-tombstones.json" ]; then base64 "$d/users-tombstones.json" | tr -d '\n'; fi
printf '\n'
if [ -f "$d/teams.json" ]; then base64 "$d/teams.json" | tr -d '\n'; fi
printf '\n'
if [ -f "$d/teams-tombstones.json" ]; then base64 "$d/teams-tombstones.json" | tr -d '\n'; fi
printf '\n'`

type remoteUserSnapshot struct {
	DataDir string
	Records []models.User
	Teams   []teams.Team
}

type remoteNodeAuth struct {
	DataDir    string
	Port       int
	TLS        bool
	JWTKey     string
	AdminEpoch int
}

func (h *Handler) sshDialerForNode(n nodes.Node) (*nodes.SSHDialer, error) {
	store := h.sshKeys
	if store == nil && h.cfg != nil {
		store = nodes.SharedSSHKeyStore(h.cfg.DataDir)
	}
	if store == nil {
		return nil, errors.New("cluster SSH key store unavailable")
	}
	return nodes.NewSSHDialer(store, n)
}

func decodeBase64Line(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	return base64.StdEncoding.DecodeString(s)
}

func parseRemoteUserSnapshot(out string) (*remoteUserSnapshot, error) {
	lines := strings.Split(out, "\n")
	if len(lines) < 3 {
		return nil, fmt.Errorf("unexpected remote user state output (%d lines)", len(lines))
	}
	dataDir := strings.TrimSpace(lines[0])
	if !strings.HasPrefix(dataDir, "/") || strings.ContainsAny(dataDir, "\x00\n\r") {
		return nil, fmt.Errorf("invalid remote data dir %q", dataDir)
	}
	snap := &remoteUserSnapshot{DataDir: dataDir}
	for _, line := range []string{lines[1], lines[2]} {
		raw, err := decodeBase64Line(line)
		if err != nil {
			return nil, fmt.Errorf("decode remote user state: %w", err)
		}
		if len(raw) == 0 {
			continue
		}
		var recs []models.User
		if err := json.Unmarshal(raw, &recs); err != nil {
			return nil, fmt.Errorf("parse remote user state: %w", err)
		}
		snap.Records = append(snap.Records, recs...)
	}
	if len(lines) > 3 {
		if raw, err := decodeBase64Line(lines[3]); err == nil && len(raw) > 0 {
			var disk struct {
				Teams   map[string]teams.Team `json:"teams"`
				Retired []string              `json:"retired"`
			}
			if err := json.Unmarshal(raw, &disk); err != nil {
				return nil, fmt.Errorf("parse remote teams: %w", err)
			}
			for _, t := range disk.Teams {
				snap.Teams = append(snap.Teams, t)
			}
			for _, name := range disk.Retired {
				if _, active := disk.Teams[name]; active {
					continue
				}
				snap.Teams = append(snap.Teams, teams.Team{Name: name, Deleted: true})
			}
		} else if err != nil {
			return nil, fmt.Errorf("decode remote teams state: %w", err)
		}
	}
	if len(lines) > 4 {
		if raw, err := decodeBase64Line(lines[4]); err == nil && len(raw) > 0 {
			var recs []teams.Team
			if err := json.Unmarshal(raw, &recs); err != nil {
				return nil, fmt.Errorf("parse remote team tombstones: %w", err)
			}
			snap.Teams = append(snap.Teams, recs...)
		} else if err != nil {
			return nil, fmt.Errorf("decode remote team tombstones: %w", err)
		}
	}
	return snap, nil
}

func (h *Handler) pullRemoteNodeUsers(ctx context.Context, n nodes.Node) (*remoteUserSnapshot, error) {
	d, err := h.sshDialerForNode(n)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	out, err := d.Run(ctx, remoteUsersStateScript, 15*time.Second)
	if err != nil {
		return nil, err
	}
	return parseRemoteUserSnapshot(out)
}

func parseRemoteNodeAuth(out string, dataDir string, records []models.User) (*remoteNodeAuth, error) {
	lines := strings.Split(out, "\n")
	if len(lines) < 3 {
		return nil, fmt.Errorf("unexpected remote node config output (%d lines)", len(lines))
	}
	cfgRaw, err := decodeBase64Line(lines[1])
	if err != nil {
		return nil, err
	}
	keyRaw, err := decodeBase64Line(lines[2])
	if err != nil {
		return nil, err
	}
	auth := &remoteNodeAuth{DataDir: dataDir, Port: 8080}
	if len(cfgRaw) > 0 {
		var cfg struct {
			Values map[string]any `json:"values"`
		}
		if err := json.Unmarshal(cfgRaw, &cfg); err != nil {
			return nil, fmt.Errorf("parse remote config.json: %w", err)
		}
		if v, ok := cfg.Values["server.port"]; ok {
			switch p := v.(type) {
			case float64:
				if p >= 1 && p <= 65535 {
					auth.Port = int(p)
				}
			case string:
				if n, err := strconv.Atoi(p); err == nil && n >= 1 && n <= 65535 {
					auth.Port = n
				}
			}
		}
		cert, _ := cfg.Values["server.tls_cert"].(string)
		key, _ := cfg.Values["server.tls_key"].(string)
		domain, _ := cfg.Values["server.tls_domain"].(string)
		auth.TLS = domain != "" || (cert != "" && key != "")
	}
	auth.JWTKey = strings.TrimSpace(string(keyRaw))
	if auth.JWTKey == "" {
		return nil, errors.New("remote jwt.key is missing or unreadable")
	}
	for _, u := range records {
		if u.Username == "admin" && !u.Deleted && u.Active {
			auth.AdminEpoch = u.SessionEpoch
			break
		}
	}
	return auth, nil
}

func (h *Handler) readRemoteNodeAuth(ctx context.Context, n nodes.Node, snap *remoteUserSnapshot) (*remoteNodeAuth, error) {
	d, err := h.sshDialerForNode(n)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	cmd := "d=" + shellQuote(snap.DataDir) + `
printf '%s\n' "$d"
if [ -f "$d/config.json" ]; then base64 "$d/config.json" | tr -d '\n'; fi
printf '\n'
if [ -f "$d/jwt.key" ]; then base64 "$d/jwt.key" | tr -d '\n'; fi
printf '\n'`
	out, err := d.Run(ctx, cmd, 15*time.Second)
	if err != nil {
		return nil, err
	}
	return parseRemoteNodeAuth(out, snap.DataDir, snap.Records)
}

func mintNodeAdminJWT(jwtKey string, epoch int) (string, error) {
	claims := jwt.MapClaims{
		"username": "admin",
		"role":     "admin",
		"iss":      "webkvm",
		"mcp":      false,
		"epoch":    epoch,
		"exp":      time.Now().Add(5 * time.Minute).Unix(),
		"iat":      time.Now().Unix(),
	}
	t := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return t.SignedString([]byte(jwtKey))
}

const remotePostScript = `set -eu
tmp=$(mktemp)
out=$(mktemp)
trap 'rm -f "$tmp" "$out"' EXIT
base64 -d > "$tmp" <<'WEBKVM_PAYLOAD'
{{PAYLOAD}}
WEBKVM_PAYLOAD
code=$(curl -k -sS --max-time 15 --noproxy '*' -o "$out" -w '%{http_code}' \
  -H 'Content-Type: application/json' \
  -H 'Authorization: Bearer {{TOKEN}}' \
  --data-binary @"$tmp" '{{URL}}')
cat "$out"
printf '\nWEBKVM_HTTP_STATUS=%s\n' "$code"
`

// postRemoteNodeAPI posts JSON to the peer's local WebKVM API through
// `curl` over the existing cluster SSH command channel. Most hardened nodes
// set AllowTcpForwarding no, so a direct SSH port forward is not assumed.
func (h *Handler) postRemoteNodeAPI(ctx context.Context, n nodes.Node, auth *remoteNodeAuth, path string, payload []byte) ([]byte, error) {
	d, err := h.sshDialerForNode(n)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	token, err := mintNodeAdminJWT(auth.JWTKey, auth.AdminEpoch)
	if err != nil {
		return nil, err
	}
	schemes := []string{"http"}
	if auth.TLS {
		schemes = []string{"https", "http"}
	}
	var lastErr error
	for _, scheme := range schemes {
		url := scheme + "://127.0.0.1:" + strconv.Itoa(auth.Port) + path
		script := strings.NewReplacer(
			"{{PAYLOAD}}", base64.StdEncoding.EncodeToString(payload),
			"{{TOKEN}}", token,
			"{{URL}}", url,
		).Replace(remotePostScript)
		out, err := d.RunWithInput(ctx, "sh -s", script, 20*time.Second)
		if err != nil {
			lastErr = fmt.Errorf("node API over SSH failed: %w: %s", err, strings.TrimSpace(out))
			continue
		}
		const marker = "WEBKVM_HTTP_STATUS="
		pos := strings.LastIndex(out, marker)
		if pos < 0 {
			lastErr = fmt.Errorf("node API response missing status: %s", strings.TrimSpace(out))
			continue
		}
		statusStr := strings.TrimSpace(strings.TrimPrefix(out[pos:], marker))
		fields := strings.Fields(statusStr)
		if len(fields) == 0 {
			lastErr = fmt.Errorf("node API response missing status value")
			continue
		}
		code, err := strconv.Atoi(fields[0])
		if err != nil {
			lastErr = fmt.Errorf("node API response invalid status %q", statusStr)
			continue
		}
		body := strings.TrimSuffix(out[:pos], "\n")
		if code >= 300 {
			return nil, fmt.Errorf("node API %s returned HTTP %d: %s", path, code, strings.TrimSpace(body))
		}
		return []byte(body), nil
	}
	return nil, lastErr
}

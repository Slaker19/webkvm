package ha

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"webkvm/internal/sysutil"
)

var authUsernameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9._-]{0,63}$`)

// HostAuthNode is one host credential tuple for `pcs host auth`.
type HostAuthNode struct {
	Host     string `json:"host"`
	Address  string `json:"address,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password"`
}

// HostAuthRequest accepts either `nodes: [...]` or a single-node shorthand
// (`host`, optional `address`, `username`, `password`).
type HostAuthRequest struct {
	Nodes    []HostAuthNode `json:"nodes,omitempty"`
	Host     string         `json:"host,omitempty"`
	Address  string         `json:"address,omitempty"`
	Username string         `json:"username,omitempty"`
	Password string         `json:"password,omitempty"`
}

// HostAuthResult is returned on successful `pcs host auth`. It never includes
// credentials.
type HostAuthResult struct {
	OK            bool     `json:"ok"`
	Hosts         []string `json:"hosts"`
	Authenticated []string `json:"authenticated"`
}

// CodedError is an error carrying a machine-readable code for the project's
// error envelope and job tracker.
type CodedError struct {
	ErrCode string
	Message string
}

func (e *CodedError) Error() string { return e.Message }
func (e *CodedError) Code() string  { return e.ErrCode }

func newCodedError(code, msg string) error {
	return &CodedError{ErrCode: code, Message: msg}
}

func normalizeHostAuthRequest(req HostAuthRequest) ([]HostAuthNode, error) {
	nodes := req.Nodes
	if len(nodes) == 0 && (req.Host != "" || req.Address != "" || req.Username != "" || req.Password != "") {
		nodes = []HostAuthNode{{
			Host:     req.Host,
			Address:  req.Address,
			Username: req.Username,
			Password: req.Password,
		}}
	}
	if len(nodes) == 0 {
		return nil, newCodedError(CodeInvalidNodeList, "at least one node is required")
	}
	if len(nodes) > maxClusterNodes {
		return nil, newCodedError(CodeInvalidNodeList, fmt.Sprintf("at most %d nodes may be authenticated at once", maxClusterNodes))
	}

	out := make([]HostAuthNode, 0, len(nodes))
	seen := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		host := strings.TrimSpace(n.Host)
		if !PacemakerNodeRE.MatchString(host) {
			return nil, newCodedError("invalid_node_name", "host must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$")
		}
		key := strings.ToLower(host)
		if seen[key] {
			return nil, newCodedError(CodeInvalidNodeList, "duplicate host "+host)
		}
		seen[key] = true

		addr := strings.TrimSpace(n.Address)
		if addr != "" {
			ip, err := netip.ParseAddr(addr)
			if err != nil || ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.Zone() != "" {
				return nil, newCodedError("invalid_node_address", "host "+host+" needs a valid unicast IP address")
			}
			addr = ip.Unmap().String()
		}

		user := strings.TrimSpace(n.Username)
		if user == "" {
			user = "hacluster"
		}
		if !authUsernameRE.MatchString(user) {
			return nil, newCodedError("invalid_username", "username must be a valid Linux account name")
		}

		if n.Password == "" {
			return nil, newCodedError("password_required", "password is required for host "+host)
		}
		if strings.ContainsAny(n.Password, "\r\n\x00") {
			return nil, newCodedError("invalid_password", "password must not contain control or newline characters")
		}

		out = append(out, HostAuthNode{
			Host:     host,
			Address:  addr,
			Username: user,
			Password: n.Password,
		})
	}
	return out, nil
}

// HostAuth runs `pcs host auth -u <user> <hosts...>` to authenticate cluster
// hosts with pcsd.
//
// Credential delivery mechanism (pcs 0.12):
//   - Passwords are NEVER passed on argv (`-p` is forbidden because argv is
//     visible via /proc/<pid>/cmdline and `ps`).
//   - `pcs 0.12` calls Python's `getpass.getpass()`, which opens `/dev/tty`
//     directly when the parent process has a controlling terminal and falls
//     back to stdin when detached. We therefore run `pcs` via
//     `sysutil.PTYCommandRunner.RunPTY` (backed by `creack/pty`, giving `pcs`
//     an isolated PTY slave as its `/dev/tty` with echo disabled by getpass)
//     and fall back to `sysutil.InputCommandRunner.RunInput` if the injected
//     runner only implements stdin.
//   - Credentials stay in memory for this single call only, temporary byte
//     buffers are cleared immediately after execution, and any password value is
//     scrubbed from captured output and error messages before returning.
func HostAuth(ctx context.Context, env ClusterEnv, req HostAuthRequest) (HostAuthResult, error) {
	if pve, err := env.PVEManaged(ctx); err != nil || pve {
		return HostAuthResult{}, newCodedError(CodeProxmoxManaged, ProxmoxManagedMessage)
	}
	nodes, err := normalizeHostAuthRequest(req)
	if err != nil {
		return HostAuthResult{}, err
	}
	if env.Runner == nil {
		return HostAuthResult{}, newCodedError("runner_unavailable", "command runner unavailable")
	}

	secrets := make([]string, 0, len(nodes))
	allHosts := make([]string, 0, len(nodes))
	for _, n := range nodes {
		secrets = append(secrets, n.Password)
		allHosts = append(allHosts, n.Host)
	}

	// Group nodes that share (username, password) so the common single-password
	// multi-host flow executes a single `pcs host auth -u <user> <hosts...>` call,
	// while heterogeneous credentials still succeed cleanly per group.
	type credKey struct{ user, pass string }
	groups := make(map[credKey][]HostAuthNode)
	order := make([]credKey, 0, len(nodes))
	for _, n := range nodes {
		k := credKey{user: n.Username, pass: n.Password}
		if _, exists := groups[k]; !exists {
			order = append(order, k)
		}
		groups[k] = append(groups[k], n)
	}

	for _, k := range order {
		batch := groups[k]
		args := []string{"host", "auth", "-u", k.user}
		for _, n := range batch {
			args = append(args, n.Host)
			if n.Address != "" {
				args = append(args, "addr="+n.Address)
			}
		}

		if err := runPCSHostAuth(ctx, env.Runner, k.pass, args, secrets); err != nil {
			return HostAuthResult{}, err
		}

		// Authentication is the trust-on-first-use moment: record the pcsd
		// certificate of every host we just authenticated so later probes can
		// require that exact peer. pcs 0.12 does not write ssl_cert into
		// known-hosts, so without this the token has no peer to be checked against.
		for _, n := range batch {
			if err := pinPCSDHost(ctx, env, n.Host, n.Address); err != nil {
				return HostAuthResult{}, err
			}
		}
	}

	return HostAuthResult{
		OK:            true,
		Hosts:         allHosts,
		Authenticated: allHosts,
	}, nil
}

func runPCSHostAuth(ctx context.Context, runner sysutil.CommandRunner, password string, args []string, secrets []string) error {
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	// Build stdin/pty payload as a mutable slice and wipe it right after exec.
	payload := make([]byte, len(password)+1)
	copy(payload, password)
	payload[len(password)] = '\n'
	defer clear(payload)

	var (
		out []byte
		err error
	)
	switch r := runner.(type) {
	case sysutil.PTYCommandRunner:
		out, err = r.RunPTY(cctx, "pcs", payload, args...)
	case sysutil.InputCommandRunner:
		out, err = r.RunInput(cctx, "pcs", payload, args...)
	default:
		return newCodedError("runner_unavailable", "command runner does not support PTY or stdin input for pcs host auth")
	}

	if err != nil {
		cleanOut := tail([]byte(scrubSecrets(string(out), secrets)))
		cleanErr := scrubSecrets(err.Error(), secrets)
		if cleanOut != "" {
			return newCodedError("pcs_host_auth_failed", fmt.Sprintf("pcs host auth failed: %s: %s", cleanErr, cleanOut))
		}
		return newCodedError("pcs_host_auth_failed", fmt.Sprintf("pcs host auth failed: %s", cleanErr))
	}
	return nil
}

func scrubSecrets(text string, secrets []string) string {
	for _, s := range secrets {
		if s != "" {
			text = strings.ReplaceAll(text, s, "[REDACTED]")
		}
	}
	return text
}

var _ = errors.New

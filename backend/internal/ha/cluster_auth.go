package ha

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// shortHostName is the short (first-label) form used to match this node's own
// entry in the request, which may carry a FQDN while the hostname is short.
func shortHostName(h string) string {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if short, _, cut := strings.Cut(h, "."); cut {
		return short
	}
	return h
}

var authUsernameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9._-]{0,63}$`)

// HostAuthNode is one host credential tuple for the assisted pcsd authentication.
//
// PCSDFingerprint is the SHA-256 of the node's pcsd certificate as read by
// the administrator on the node itself. It is required unless an approved
// identity is already stored; RotatePCSDPin must be set to replace one.
type HostAuthNode struct {
	Host            string `json:"host"`
	Address         string `json:"address,omitempty"`
	Username        string `json:"username,omitempty"`
	Password        string `json:"password"`
	PCSDFingerprint string `json:"pcsd_fingerprint,omitempty"`
	RotatePCSDPin   bool   `json:"rotate_pcsd_pin,omitempty"`
}

// HostAuthRequest accepts either `nodes: [...]` or a single-node shorthand
// (`host`, optional `address`, `username`, `password`).
type HostAuthRequest struct {
	Nodes    []HostAuthNode `json:"nodes,omitempty"`
	Host     string         `json:"host,omitempty"`
	Address  string         `json:"address,omitempty"`
	Username string         `json:"username,omitempty"`
	Password string         `json:"password,omitempty"`

	PCSDFingerprint string `json:"pcsd_fingerprint,omitempty"`
	RotatePCSDPin   bool   `json:"rotate_pcsd_pin,omitempty"`
}

// HostAuthResult is returned on successful `pcs host auth`. It never includes
// credentials.
type HostAuthResult struct {
	OK            bool     `json:"ok"`
	Hosts         []string `json:"hosts"`
	Authenticated []string `json:"authenticated"`
	// PCSDPins maps each host to the approved pcsd fingerprint the request
	// was verified against (public data, not a secret).
	PCSDPins map[string]string `json:"pcsd_pins,omitempty"`
	// Repaired lists local files WebKVM moved aside so the request could work
	// (the distro's placeholder corosync.conf blocks pcsd known-hosts writes).
	Repaired []string `json:"repaired,omitempty"`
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
	if len(nodes) == 0 && (req.Host != "" || req.Address != "" || req.Username != "" || req.Password != "" || req.PCSDFingerprint != "") {
		nodes = []HostAuthNode{{
			Host:            req.Host,
			Address:         req.Address,
			Username:        req.Username,
			Password:        req.Password,
			PCSDFingerprint: req.PCSDFingerprint,
			RotatePCSDPin:   req.RotatePCSDPin,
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
			ip, ok := parseValidNodeIP(addr)
			if !ok {
				return nil, newCodedError("invalid_node_address", "host "+host+" needs a valid unicast IP address")
			}
			addr = ip.String()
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

		fp := ""
		if strings.TrimSpace(n.PCSDFingerprint) != "" {
			var err error
			if fp, err = NormalizePCSDFingerprint(n.PCSDFingerprint); err != nil {
				return nil, err
			}
		}

		out = append(out, HostAuthNode{
			Host:            host,
			Address:         addr,
			Username:        user,
			Password:        n.Password,
			PCSDFingerprint: fp,
			RotatePCSDPin:   n.RotatePCSDPin,
		})
	}
	return out, nil
}

// HostAuth authenticates cluster hosts with pcsd for the assisted flow.
//
// Credential handling (audit finding #8):
//   - The hacluster password is sent ONLY by WebKVM itself, as the pcsd
//     /remote/auth exchange, over a TLS connection pinned to the
//     administrator-approved certificate of that host. A peer presenting any
//     other certificate fails the handshake before a request byte is written.
//     pcs 0.12 never sees the password (its own connections do not verify
//     pcsd's certificate).
//   - Before any password is used, every host needs an approved identity
//     (stored, or supplied as pcsd_fingerprint and confirmed with
//     rotate_pcsd_pin when it replaces one) and the local registration channel
//     (this node's pcsd, pinned to its pcsd.crt, authenticated with this
//     node's own token) must be verified.
//   - Tokens are registered through the local pcsd /remote/known_hosts_change,
//     which saves and synchronises known-hosts exactly like pcs host auth.
//     The identity is approved only after the token is stored.
//   - Passwords and tokens are never put on argv, in logs or in errors; the
//     request body is cleared after use.
func HostAuth(ctx context.Context, env ClusterEnv, req HostAuthRequest) (HostAuthResult, error) {
	if pve, err := env.PVEManaged(ctx); err != nil || pve {
		return HostAuthResult{}, newCodedError(CodeProxmoxManaged, ProxmoxManagedMessage)
	}
	nodes, err := normalizeHostAuthRequest(req)
	if err != nil {
		return HostAuthResult{}, err
	}

	secrets := make([]string, 0, len(nodes))
	allHosts := make([]string, 0, len(nodes))
	for _, n := range nodes {
		secrets = append(secrets, n.Password)
		allHosts = append(allHosts, n.Host)
	}

	// 1. Resolve the approved identity of every host (no network). Any host
	//    without one stops the whole request before a password is used.
	type pinPlan struct{ expected, stored, addr string }
	plans := make(map[string]pinPlan, len(nodes))
	for _, n := range nodes {
		expected, stored, err := resolvePCSDPin(env, n.Host, n.PCSDFingerprint, n.RotatePCSDPin)
		if err != nil {
			return HostAuthResult{}, err
		}
		plans[n.Host] = pinPlan{expected: expected, stored: stored}
	}

	// 2. Fix the IP each host is contacted at; it is also the dest_list
	//    address registered in known-hosts.
	for _, n := range nodes {
		addr := n.Address
		if addr == "" {
			ips, err := env.lookupHost(ctx, n.Host)
			if err != nil || len(ips) == 0 {
				return HostAuthResult{}, newCodedError(CodePCSDUnverified, fmt.Sprintf(
					"%s does not resolve to an address; no credentials were sent", n.Host))
			}
			parsed := filterValidNodeIPs(ips)
			if len(parsed) == 0 {
				return HostAuthResult{}, newCodedError(CodePCSDUnverified, fmt.Sprintf(
					"%s resolved to no valid unicast address; no credentials were sent", n.Host))
			}
			addr = parsed[0]
		}
		p := plans[n.Host]
		p.addr = addr
		plans[n.Host] = p
	}

	// 3. Verify the local registration channel before any password is sent.
	register := env.PCSDRegisterKnownHosts
	repaired := make([]string, 0, 1)
	if register == nil {
		// The distro package ships a corosync.conf that describes no cluster but
		// sets cluster_name, which makes pcsd answer known_hosts_change without
		// saving. On Debian 13 that left the operator unable to authenticate a
		// host. Intent is explicit here (formation request with credentials) and
		// the placeholder is backed up, so park it instead of blocking.
		if corosyncDefaultConfig(env.CorosyncConf) {
			if parked, err := parkCorosyncPlaceholder(env.CorosyncConf); err == nil {
				repaired = append(repaired, parked)
			}
		}
		local, err := prepareLocalPCSD(ctx, env)
		if errors.Is(err, errKnownHostsMissing) {
			// Seed this node's own entry with the credentials the caller gave
			// for it (pcs 0.12 on Debian 13 writes the file on first auth).
			name, _ := env.Hostname()
			seeded := false
			for _, n := range nodes {
				p, ok := plans[n.Host]
				if !ok || p.addr == "" || n.Password == "" {
					continue
				}
				if n.Host != name && shortHostName(n.Host) != shortHostName(name) {
					continue
				}
				user := n.Username
				if user == "" {
					user = "hacluster"
				}
				local, err = bootstrapLocalPCSD(ctx, env, p.addr, user, n.Password)
				seeded = true
				break
			}
			if !seeded {
				return HostAuthResult{}, err
			}
		}
		if err != nil {
			return HostAuthResult{}, err
		}
		register = local.register
	}
	exchange := env.PCSDAuthExchange
	if exchange == nil {
		exchange = func(ctx context.Context, _, addr, fp, user, pass string) (string, error) {
			return pcsdAuthExchange(ctx, net.JoinHostPort(addr, pcsdDialPort), fp, user, pass, env.pcsdDialContext)
		}
	}
	port, err := strconv.Atoi(pcsdDialPort)
	if err != nil {
		return HostAuthResult{}, newCodedError(CodePCSDUnverified, "invalid pcsd port")
	}

	// 4. Exchange each password for a token over the pinned connection.
	entries := make([]PCSDKnownHost, 0, len(nodes))
	defer func() {
		for i := range entries {
			entries[i].Token = ""
		}
	}()
	for _, n := range nodes {
		p := plans[n.Host]
		tok, err := exchange(ctx, n.Host, p.addr, p.expected, n.Username, n.Password)
		if err != nil {
			code := codedErrorCode(err, "pcs_host_auth_failed")
			return HostAuthResult{}, newCodedError(code, fmt.Sprintf("pcsd authentication of %s (%s) failed: %s",
				n.Host, p.addr, scrubSecrets(err.Error(), secrets)))
		}
		entries = append(entries, PCSDKnownHost{Name: n.Host, Token: tok, Addr: p.addr, Port: port})
	}

	// 5. Register every token in one known-hosts change on the local pcsd.
	tokens := make([]string, 0, len(entries)+1)
	for _, e := range entries {
		tokens = append(tokens, e.Token)
	}
	if err := register(ctx, entries); err != nil {
		code := codedErrorCode(err, CodePCSDKnownHostsFailed)
		return HostAuthResult{}, newCodedError(code, scrubSecrets(scrubSecrets(err.Error(), secrets), tokens))
	}
	// pcsd's 200 is not proof: verify the entries reached known-hosts. Only the
	// real pcsd channel is checked; injected fakes do not write the file.
	if env.PCSDRegisterKnownHosts == nil {
		if err := verifyKnownHostsPersisted(env.PcsKnownHosts, entries); err != nil {
			return HostAuthResult{}, err
		}
	}

	// 6. Persist the identities the administrator approved and WebKVM just
	//    used. Compare-and-swap against the value seen in step 1 so a
	//    concurrent approval or rotation is never silently overwritten.
	for _, n := range nodes {
		p := plans[n.Host]
		if err := approvePCSDIdentity(env, n.Host, p.expected, p.stored, n.RotatePCSDPin, time.Now()); err != nil {
			return HostAuthResult{}, err
		}
	}

	pins := make(map[string]string, len(plans))
	for h, p := range plans {
		pins[h] = p.expected
	}
	return HostAuthResult{
		OK:            true,
		Hosts:         allHosts,
		Authenticated: allHosts,
		PCSDPins:      pins,
		Repaired:      repaired,
	}, nil
}

func scrubSecrets(text string, secrets []string) string {
	for _, s := range secrets {
		if s != "" {
			text = strings.ReplaceAll(text, s, "[REDACTED]")
		}
	}
	return text
}

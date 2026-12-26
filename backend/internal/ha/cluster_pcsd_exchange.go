package ha

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Credential exchange with pcsd over the pinned channel (audit finding #8).
//
// pcs 0.12 talks to pcsd with SSL_VERIFYPEER=0 (pcs/common/node_communicator.py,
// _create_request_handle), so handing the hacluster password to
// `pcs host auth` would send it over a connection whose peer is never
// verified. Instead WebKVM performs the documented exchange itself, on the
// TLS connection pinned to the administrator-approved certificate, and then
// registers the resulting token in the local pcsd known-hosts.
//
// Protocol evidence: ClusterLabs/pcs tag v0.12.1, commit 89d9bfd6bf24.
//   - pcs/daemon/app/auth.py LegacyAuth, route "/remote/auth": POST form
//     fields username/password; 200 with the token as the body; an EMPTY
//     body when authentication fails; 400 when the token cannot be stored.
//     pcsd/pcsd.rb auth_gui_against_nodes consumes it as `response.strip`.
//   - pcs/settings.py.in pcsd_token_max_bytes = 256.
//   - pcsd/remote.rb known_hosts_change (dispatched from /remote/<command>):
//     form field data_json {"known_hosts_add": {name: {"token", "dest_list":
//     [{"addr","port"}]}}, "known_hosts_remove": []}; saved with
//     Cfgsync::save_sync_new_known_hosts (local file + corosync nodes);
//     200 '' on success, 400 / 403 otherwise. Requires FULL permission, i.e.
//     a token authenticated by the "token" cookie (auth.py TokenAuthProvider).
//   - pcs/common/host.py PcsKnownHost: known-hosts entries are
//     {name: {"token", "dest_list": [{"addr","port"}]}}.

const (
	pcsdTokenMaxBytes = 256 // pcs/settings.py.in pcsd_token_max_bytes

	// CodePCSDInvalidResponse: pcsd answered with something the contract does
	// not allow (redirect, non-200, oversized or malformed token).
	CodePCSDInvalidResponse = "pcsd_invalid_response"
	// CodePCSDKnownHostsFailed: the local pcsd refused to store the token.
	CodePCSDKnownHostsFailed = "pcsd_known_hosts_failed"
)

// PCSDKnownHost is one token to register in the local pcsd known-hosts.
type PCSDKnownHost struct {
	Name  string
	Token string
	Addr  string
	Port  int
}

// validPCSDToken accepts what can travel as the "token" cookie value: 1–256
// printable ASCII characters without separators.
func validPCSDToken(tok string) bool {
	if tok == "" || len(tok) > pcsdTokenMaxBytes {
		return false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if c <= 0x20 || c >= 0x7f || c == ';' || c == ',' || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// pcsdAuthExchange sends username/password to /remote/auth on hostport over a
// connection pinned to expectedFP and returns the issued token. A handshake
// with another certificate fails before any request byte is written.
func pcsdAuthExchange(ctx context.Context, hostport, expectedFP, username, password string, dialContext func(ctx context.Context, network, addr string) (net.Conn, error)) (string, error) {
	form := url.Values{"username": {username}, "password": {password}}
	body := form.Encode()
	defer func() { body = "" }()

	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, "https://"+hostport+"/remote/auth", strings.NewReader(body))
	if err != nil {
		return "", newCodedError(CodePCSDUnverified, "could not build the pcsd request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := pinnedPCSDClientWithDialer(expectedFP, dialContext).Do(req)
	if err != nil {
		var ce *CodedError
		if errors.As(err, &ce) {
			return "", newCodedError(ce.ErrCode, ce.Message+"; no credentials were sent")
		}
		return "", newCodedError(CodePCSDUnverified, "pcsd could not be reached over the pinned connection")
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, pcsdTokenMaxBytes+3))
	if err != nil {
		return "", newCodedError(CodePCSDInvalidResponse, "pcsd response could not be read")
	}
	defer clear(raw)
	if resp.StatusCode != http.StatusOK {
		return "", newCodedError(CodePCSDInvalidResponse, fmt.Sprintf("pcsd answered /remote/auth with HTTP %d", resp.StatusCode))
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", newCodedError("pcs_host_auth_failed", "pcsd rejected the credentials")
	}
	if !validPCSDToken(tok) {
		return "", newCodedError(CodePCSDInvalidResponse, "pcsd returned a malformed token")
	}
	return tok, nil
}

// errKnownHostsMissing marks a node whose pcsd has not written known-hosts yet.
// pcs 0.12 does this on Debian 13 until the first `pcs host auth`, so the
// caller seeds the file instead of failing the whole request.
var errKnownHostsMissing = errors.New("pcsd known-hosts does not exist yet")

// localPCSD is the verified channel to this node's own pcsd, used to register
// tokens in known-hosts.
type localPCSD struct {
	hostport string
	fp       string
	token    string
}

// prepareLocalPCSD resolves and verifies the local registration channel. It
// runs before any password is sent so that a token can never be obtained and
// then handed to an unverified local peer.
func prepareLocalPCSD(ctx context.Context, env ClusterEnv) (localPCSD, error) {
	fail := func(msg string) (localPCSD, error) {
		return localPCSD{}, newCodedError(CodePCSDLocalUnavailable, msg+"; no credentials were sent")
	}
	certPEM, err := os.ReadFile(env.PcsdCertPath)
	if err != nil {
		return fail("the local pcsd certificate could not be read")
	}
	fp := pemCertSHA256(string(certPEM))
	if fp == "" {
		return fail("the local pcsd certificate is not a valid PEM certificate")
	}
	name, err := env.Hostname()
	if err != nil || name == "" {
		return fail("the local node name is unknown")
	}
	data, err := os.ReadFile(env.PcsKnownHosts)
	if errors.Is(err, fs.ErrNotExist) {
		return localPCSD{}, errKnownHostsMissing
	}
	if err != nil {
		return fail("pcsd known-hosts could not be read")
	}
	var kh struct {
		KnownHosts map[string]struct {
			Token    string `json:"token"`
			DestList []struct {
				Addr string `json:"addr"`
				Port int    `json:"port"`
			} `json:"dest_list"`
		} `json:"known_hosts"`
	}
	if json.Unmarshal(data, &kh) != nil {
		return fail("pcsd known-hosts is malformed")
	}
	entry, ok := kh.KnownHosts[name]
	if !ok {
		if short, _, cut := strings.Cut(name, "."); cut {
			entry, ok = kh.KnownHosts[short]
		}
	}
	if !ok || !validPCSDToken(entry.Token) || len(entry.DestList) == 0 {
		return fail("this node (" + name + ") is not authenticated in its own pcsd known-hosts")
	}
	d := entry.DestList[0]
	port := d.Port
	if port == 0 {
		port, _ = strconv.Atoi(pcsdPort)
	}
	if d.Addr == "" || port < 1 || port > 65535 {
		return fail("the local pcsd destination in known-hosts is invalid")
	}
	// Loopback first: the recorded address may be one this machine had before,
	// and may now belong to another one. The certificate decides either way.
	for _, addr := range []string{"127.0.0.1", d.Addr} {
		l := localPCSD{hostport: net.JoinHostPort(addr, strconv.Itoa(port)), fp: fp, token: entry.Token}
		if verifyPCSDIdentityAt(ctx, l.hostport, fp) == nil {
			return l, nil
		}
	}
	return fail("the local pcsd endpoint does not present this node's pcsd certificate")
}

// bootstrapLocalPCSD creates this node's own known-hosts entry. pcs 0.12
// (Debian 13) only writes the file on the first `pcs host auth`, so a fresh
// node could not register tokens at all. The operator-supplied credentials for
// this node are exchanged against its own pinned pcsd and the token is
// registered, which makes pcsd write and synchronise known-hosts.
func bootstrapLocalPCSD(ctx context.Context, env ClusterEnv, addr, user, pass string) (localPCSD, error) {
	fail := func(msg string) (localPCSD, error) {
		return localPCSD{}, newCodedError(CodePCSDLocalUnavailable, msg+"; no credentials were sent")
	}
	certPEM, err := os.ReadFile(env.PcsdCertPath)
	if err != nil {
		return fail("the local pcsd certificate could not be read")
	}
	fp := pemCertSHA256(string(certPEM))
	if fp == "" {
		return fail("the local pcsd certificate is not a valid PEM certificate")
	}
	name, err := env.Hostname()
	if err != nil || name == "" {
		return fail("the local node name is unknown")
	}
	tok, err := pcsdAuthExchange(ctx, net.JoinHostPort(addr, pcsdDialPort), fp, user, pass, env.pcsdDialContext)
	if err != nil {
		return localPCSD{}, err
	}
	port, _ := strconv.Atoi(pcsdDialPort)
	l := localPCSD{hostport: net.JoinHostPort(addr, strconv.Itoa(port)), fp: fp, token: tok}
	if err := verifyPCSDIdentityAt(ctx, l.hostport, fp); err != nil {
		return fail("the local pcsd endpoint does not present this node's pcsd certificate")
	}
	if err := l.register(ctx, []PCSDKnownHost{{Name: name, Token: tok, Addr: addr, Port: port}}); err != nil {
		return localPCSD{}, err
	}
	return prepareLocalPCSD(ctx, env)
}

// register stores tokens through /remote/known_hosts_change on the pinned
// local channel; pcsd saves them and synchronises the cluster nodes.
func (l localPCSD) register(ctx context.Context, hosts []PCSDKnownHost) error {
	add := make(map[string]any, len(hosts))
	for _, h := range hosts {
		add[h.Name] = map[string]any{
			"token":     h.Token,
			"dest_list": []map[string]any{{"addr": h.Addr, "port": h.Port}},
		}
	}
	payload, err := json.Marshal(map[string]any{"known_hosts_add": add, "known_hosts_remove": []string{}})
	if err != nil {
		return newCodedError(CodePCSDKnownHostsFailed, "could not encode the known-hosts change")
	}
	defer clear(payload)
	body := url.Values{"data_json": {string(payload)}}.Encode()

	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, "https://"+l.hostport+"/remote/known_hosts_change", strings.NewReader(body))
	if err != nil {
		return newCodedError(CodePCSDKnownHostsFailed, "could not build the known-hosts request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "token", Value: l.token})

	resp, err := pinnedPCSDClient(l.fp).Do(req)
	if err != nil {
		return newCodedError(CodePCSDKnownHostsFailed, "the local pcsd could not be reached over the pinned connection")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		return newCodedError(CodePCSDKnownHostsFailed, fmt.Sprintf("the local pcsd refused to store the token (HTTP %d)", resp.StatusCode))
	}
	return nil
}

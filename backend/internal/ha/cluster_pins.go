package ha

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

// CodePCSPinMissing means the node's pcsd certificate is not pinned, so the
// probe would have to send the pcsd token to an unverified peer. It fails
// closed: pcs 0.12 (Ubuntu 24.04 and Debian 13) never writes ssl_cert into
// known-hosts, so the pin is learned when the operator authenticates the node.
const CodePCSPinMissing = "pcsd_pin_missing"

// pcsdPinsPath is where WebKVM stores the pcsd certificate fingerprints it
// learned at authentication time. It lives in the data dir so it survives
// upgrades and stays out of pcsd's own files.
func pcsdPinsPath(env ClusterEnv) string {
	if env.DataDir != "" {
		return filepath.Join(env.DataDir, "pcsd-pins.json")
	}
	if env.PcsKnownHosts != "" {
		return filepath.Join(filepath.Dir(env.PcsKnownHosts), "webkvm-pcsd-pins.json")
	}
	return ""
}

func loadPCSDPins(env ClusterEnv) map[string]string {
	path := pcsdPinsPath(env)
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var pins map[string]string
	if json.Unmarshal(data, &pins) != nil {
		return nil
	}
	return pins
}

// savePCSDPin writes the fingerprint atomically so a crash mid-write cannot
// leave a truncated file that would silently unpin every node.
func savePCSDPin(env ClusterEnv, host, fingerprint string) error {
	path := pcsdPinsPath(env)
	if path == "" {
		return errors.New("no data dir configured for pcsd pins")
	}
	pins := loadPCSDPins(env)
	if pins == nil {
		pins = make(map[string]string, 1)
	}
	pins[host] = fingerprint

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pcsd-pins-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "  ")
	if err := enc.Encode(pins); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// pcsdPinFor resolves the expected fingerprint for a host: the pin WebKVM
// learned at authentication time first, then the ssl_cert that older pcs
// releases keep in known-hosts.
func pcsdPinFor(env ClusterEnv, host, knownHostsCert string) string {
	if fp := loadPCSDPins(env)[host]; fp != "" {
		return fp
	}
	return pemCertSHA256(knownHostsCert)
}

// ensurePCSDPin returns the pin for a host, learning it on first contact when
// the host is already trusted for authentication. pcs 0.12 never writes
// ssl_cert into known-hosts, so installations authenticated before this
// release would otherwise be unable to join anything after an upgrade. The
// trust already exists (the operator authenticated the node); the pin only
// freezes the peer for later probes.
func ensurePCSDPin(ctx context.Context, env ClusterEnv, host, addr, knownHostsCert string) (string, error) {
	if fp := pcsdPinFor(env, host, knownHostsCert); fp != "" {
		return fp, nil
	}
	if err := pinPCSDHost(ctx, env, host, addr); err != nil {
		return "", err
	}
	if fp := pcsdPinFor(env, host, knownHostsCert); fp != "" {
		return fp, nil
	}
	return "", newCodedError(CodePCSPinMissing, "pcsd presented no certificate to pin for "+host)
}

// fetchPCSDCertFingerprint dials pcsd and returns the SHA-256 of the
// certificate it presents. Chain verification cannot apply here by design:
// this happens right after the operator authenticated the node with
// credentials, and it is the moment the pin is learned. Every later probe is
// verified against it, so a different peer is refused.
func fetchPCSDCertFingerprint(ctx context.Context, addr string) (string, error) {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(addr, pcsdPort), &tls.Config{
		//nolint:gosec // trust-on-first-use: the pin is what this call learns
		InsecureSkipVerify: true,
	})
	if err != nil {
		return "", err
	}
	defer conn.Close()

	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", errors.New("pcsd presented no TLS certificate")
	}
	sum := sha256.Sum256(certs[0].Raw)
	return hex.EncodeToString(sum[:]), nil
}

// pinPCSDHost records the fingerprint for one authenticated node. addr may be
// empty, in which case the host's resolved address is used.
func pinPCSDHost(ctx context.Context, env ClusterEnv, host, addr string) error {
	if addr == "" {
		if ips, err := env.lookupHost(ctx, host); err == nil && len(ips) > 0 {
			addr = ips[0]
		} else {
			addr = host
		}
	}
	fetch := env.FetchPCSDCert
	if fetch == nil {
		fetch = func(ctx context.Context, _ string, addr string) (string, error) {
			return fetchPCSDCertFingerprint(ctx, addr)
		}
	}
	fp, err := fetch(ctx, host, addr)
	if err != nil {
		return newCodedError(CodePCSPinMissing, fmt.Sprintf(
			"pcs host auth succeeded but the pcsd certificate of %s could not be pinned: %v. "+
				"The node cannot be joined until WebKVM can read it; check that pcsd listens on %s/tcp", host, err, pcsdPort))
	}
	if fp == "" {
		return newCodedError(CodePCSPinMissing, "pcsd of "+host+" presented no certificate to pin")
	}
	if err := savePCSDPin(env, host, fp); err != nil {
		return newCodedError(CodePCSPinMissing, "could not persist the pcsd pin for "+host+": "+err.Error())
	}
	return nil
}

// PCSDPinStatus reports, per host, whether a pcsd certificate is pinned either
// in WebKVM's own store or in known-hosts. Read-only: it never learns a pin.
func PCSDPinStatus(env ClusterEnv, hosts []string) map[string]bool {
	out := make(map[string]bool, len(hosts))
	if len(hosts) == 0 {
		return out
	}
	known := knownHostsSSLCerts(env)
	for _, h := range hosts {
		out[h] = pcsdPinFor(env, h, known[h]) != ""
	}
	return out
}

// knownHostsSSLCerts reads the ssl_cert field per host, tolerating every error
// because a missing or malformed file simply means "no pin from that source".
func knownHostsSSLCerts(env ClusterEnv) map[string]string {
	out := map[string]string{}
	if env.PcsKnownHosts == "" {
		return out
	}
	data, err := os.ReadFile(env.PcsKnownHosts)
	if err != nil {
		return out
	}
	var kh struct {
		KnownHosts map[string]struct {
			SSLCert string `json:"ssl_cert"`
		} `json:"known_hosts"`
	}
	if json.Unmarshal(data, &kh) != nil {
		return out
	}
	for h, v := range kh.KnownHosts {
		if v.SSLCert != "" {
			out[h] = v.SSLCert
		}
	}
	return out
}

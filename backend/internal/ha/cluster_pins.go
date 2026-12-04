package ha

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// pcsd identity model (audit finding #8).
//
// pcsd serves a self-signed certificate per node, so the HTTPS probes that
// carry the pcsd token pin it by SHA-256. The root of trust for that pin is a
// fingerprint the administrator read on the node itself (console or an
// already verified SSH session) and submitted through an authenticated admin
// session. WebKVM never learns a pin from the network:
//
//   - The assisted flow (HostAuth) requires an approved fingerprint, either
//     stored or supplied with the request, and verifies the live pcsd against
//     it before the password is handed to `pcs host auth`.
//   - The join probe only uses stored approved identities. Without one it
//     returns pcsd_pin_missing before the token leaves this host.
//   - Replacing an approved fingerprint requires an explicit rotation flag.
//   - Pins written by earlier releases (learned on first use) and ssl_cert
//     entries in pcs known-hosts are never trusted automatically: they stay
//     on disk untouched and the node must be approved again (explicit
//     migration policy).
const (
	// CodePCSPinMissing: no administrator-approved pcsd identity for the host.
	CodePCSPinMissing = "pcsd_pin_missing"
	// CodePCSPinMismatch: the peer, or the submitted fingerprint, differs from
	// the approved identity.
	CodePCSPinMismatch = "pcsd_pin_mismatch"
	// CodePCSPinConflict: the approved identity changed concurrently.
	CodePCSPinConflict = "pcsd_pin_conflict"
	// CodePCSPinInvalid: the submitted fingerprint is not a SHA-256 value.
	CodePCSPinInvalid = "invalid_pcsd_fingerprint"
	// CodePCSDUnverified: the live pcsd could not be checked against the
	// approved identity (unreachable, no certificate...).
	CodePCSDUnverified = "pcsd_identity_unverified"
	// CodePCSDLocalUnavailable: the local pcsd cannot be used to register the
	// token (no local token in known-hosts, unreadable pcsd.crt, or the local
	// endpoint presents another certificate).
	CodePCSDLocalUnavailable = "pcsd_local_unavailable"
)

const (
	pcsdIdentitiesFile       = "pcsd-identities.json"
	pcsdIdentitiesVersion    = 1
	pcsdIdentitySourceAdmin  = "admin"
	legacyPCSDPinsFile       = "pcsd-pins.json"
	legacyPCSDPinsKnownHosts = "webkvm-pcsd-pins.json"
)

// pcsdDialPort is the port the pinned TLS connections dial. Tests point it at
// an httptest server; production always uses pcsd's port.
var pcsdDialPort = pcsdPort

// PCSDIdentity is one administrator-approved pcsd certificate fingerprint.
type PCSDIdentity struct {
	SHA256         string    `json:"sha256"`
	Source         string    `json:"source"`
	ApprovedAt     time.Time `json:"approved_at"`
	PreviousSHA256 string    `json:"previous_sha256,omitempty"`
}

type pcsdIdentityStore struct {
	Version int                     `json:"version"`
	Hosts   map[string]PCSDIdentity `json:"hosts"`
}

// NormalizePCSDFingerprint accepts the formats an administrator is likely to
// paste (`openssl x509 -fingerprint -sha256` output, colon separated or bare
// hex) and returns 64 lowercase hex digits.
func NormalizePCSDFingerprint(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if i := strings.LastIndexByte(s, '='); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimPrefix(strings.ToLower(s), "sha256:")
	s = strings.NewReplacer(":", "", " ", "").Replace(s)
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return "", newCodedError(CodePCSPinInvalid, "the pcsd certificate fingerprint must be a SHA-256 value (64 hex digits)")
	}
	return s, nil
}

func pcsdIdentitiesPath(env ClusterEnv) string {
	if env.DataDir != "" {
		return filepath.Join(env.DataDir, pcsdIdentitiesFile)
	}
	if env.PcsKnownHosts != "" {
		return filepath.Join(filepath.Dir(env.PcsKnownHosts), "webkvm-"+pcsdIdentitiesFile)
	}
	return ""
}

// loadPCSDIdentities reads the approved identities. A missing file is an
// empty store; an unreadable or malformed one is an error so callers fail
// closed instead of treating it as "nothing approved" and overwriting it.
func loadPCSDIdentities(env ClusterEnv) (map[string]PCSDIdentity, error) {
	path := pcsdIdentitiesPath(env)
	if path == "" {
		return nil, errors.New("no data dir configured for pcsd identities")
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]PCSDIdentity{}, nil
	}
	if err != nil {
		return nil, err
	}
	var st pcsdIdentityStore
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("%s is malformed: %w", path, err)
	}
	if st.Version != pcsdIdentitiesVersion {
		return nil, fmt.Errorf("%s has unsupported version %d", path, st.Version)
	}
	out := make(map[string]PCSDIdentity, len(st.Hosts))
	for host, id := range st.Hosts {
		fp, err := NormalizePCSDFingerprint(id.SHA256)
		if err != nil || id.Source != pcsdIdentitySourceAdmin {
			continue // never trust an entry that was not approved by an admin
		}
		id.SHA256 = fp
		out[host] = id
	}
	return out, nil
}

// approvedPCSDPin returns the approved fingerprint for host, or a
// pcsd_pin_missing error when there is none or the store cannot be read.
func approvedPCSDPin(env ClusterEnv, host string) (string, error) {
	ids, err := loadPCSDIdentities(env)
	if err != nil {
		return "", newCodedError(CodePCSPinMissing, "approved pcsd identities could not be read: "+err.Error())
	}
	if fp := ids[host].SHA256; fp != "" {
		return fp, nil
	}
	return "", newCodedError(CodePCSPinMissing, "no administrator-approved pcsd certificate fingerprint for "+host+
		"; authenticate the node from WebKVM with the fingerprint read on its console")
}

var pcsdIdentitiesMu sync.Mutex

// updatePCSDIdentities applies fn to a fresh copy of the store under a process
// mutex and an exclusive flock, then writes it atomically (fsync, rename,
// directory fsync). Reading inside the lock is what prevents lost updates
// when two approvals race.
func updatePCSDIdentities(env ClusterEnv, fn func(map[string]PCSDIdentity) error) error {
	path := pcsdIdentitiesPath(env)
	if path == "" {
		return errors.New("no data dir configured for pcsd identities")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	pcsdIdentitiesMu.Lock()
	defer pcsdIdentitiesMu.Unlock()

	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()

	ids, err := loadPCSDIdentities(env)
	if err != nil {
		return err
	}
	if err := fn(ids); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".pcsd-identities-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "  ")
	if err := enc.Encode(pcsdIdentityStore{Version: pcsdIdentitiesVersion, Hosts: ids}); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// approvePCSDIdentity records fp for host. observed is the approved value the
// caller saw when it decided (empty for a first approval): if the store holds
// something else now, a concurrent change happened and the call refuses
// rather than silently overwriting it. Replacing an existing value requires
// rotate.
func approvePCSDIdentity(env ClusterEnv, host, fp, observed string, rotate bool, now time.Time) error {
	return updatePCSDIdentities(env, func(ids map[string]PCSDIdentity) error {
		cur := ids[host].SHA256
		if cur == fp {
			return nil
		}
		if cur != observed {
			return newCodedError(CodePCSPinConflict, "the approved pcsd identity of "+host+" changed concurrently; review it and retry")
		}
		if cur != "" && !rotate {
			return newCodedError(CodePCSPinMismatch, "the fingerprint differs from the approved pcsd identity of "+host+"; confirm the rotation explicitly")
		}
		ids[host] = PCSDIdentity{
			SHA256:         fp,
			Source:         pcsdIdentitySourceAdmin,
			ApprovedAt:     now.UTC(),
			PreviousSHA256: cur,
		}
		return nil
	})
}

// resolvePCSDPin decides which fingerprint the next connection to host must
// present. It returns the expected value and the currently stored approval
// (for the compare-and-swap in approvePCSDIdentity). It never touches the
// network.
func resolvePCSDPin(env ClusterEnv, host, provided string, rotate bool) (expected, stored string, err error) {
	ids, err := loadPCSDIdentities(env)
	if err != nil {
		return "", "", newCodedError(CodePCSPinMissing, "approved pcsd identities could not be read: "+err.Error())
	}
	stored = ids[host].SHA256
	switch {
	case provided == "" && stored == "":
		return "", "", newCodedError(CodePCSPinMissing, "no approved pcsd certificate fingerprint for "+host+
			"; read it on the node (openssl x509 -in /var/lib/pcsd/pcsd.crt -noout -fingerprint -sha256) and submit it")
	case provided == "":
		return stored, stored, nil
	case stored == "" || stored == provided:
		return provided, stored, nil
	case !rotate:
		return "", stored, newCodedError(CodePCSPinMismatch, "the submitted fingerprint differs from the approved pcsd identity of "+host+
			"; verify the new certificate on the node and confirm the rotation")
	default:
		return provided, stored, nil
	}
}

// pcsdPinnedTLSConfig is the only TLS configuration used to talk to pcsd.
// Chain verification cannot apply to pcsd's self-signed certificate, so the
// leaf is checked against an approved fingerprint in VerifyPeerCertificate on
// the same handshake. An empty fingerprint refuses every peer: nothing is
// ever learned from this connection.
func pcsdPinnedTLSConfig(expectedFP string) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		//nolint:gosec // the peer is verified against an approved pin in VerifyPeerCertificate
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if expectedFP == "" {
				return newCodedError(CodePCSPinMissing, "pcsd TLS certificate is not pinned to an approved identity")
			}
			if len(rawCerts) == 0 {
				return newCodedError(CodePCSDUnverified, "pcsd presented no TLS certificate")
			}
			sum := sha256.Sum256(rawCerts[0])
			if !strings.EqualFold(hex.EncodeToString(sum[:]), expectedFP) {
				return newCodedError(CodePCSPinMismatch, "pcsd TLS certificate fingerprint mismatch against the approved identity")
			}
			return nil
		},
	}
}

// verifyPCSDIdentity completes a TLS handshake with pcsd and succeeds only if
// the presented certificate matches expectedFP. It sends no application data.
func verifyPCSDIdentity(ctx context.Context, addr, expectedFP string) error {
	return verifyPCSDIdentityAt(ctx, net.JoinHostPort(addr, pcsdDialPort), expectedFP)
}

// verifyPCSDIdentityAt is verifyPCSDIdentity for an explicit host:port.
func verifyPCSDIdentityAt(ctx context.Context, hostport, expectedFP string) error {
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 5 * time.Second},
		Config:    pcsdPinnedTLSConfig(expectedFP),
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := dialer.DialContext(cctx, "tcp", hostport)
	if err != nil {
		var ce *CodedError
		if errors.As(err, &ce) {
			return ce
		}
		return newCodedError(CodePCSDUnverified, "pcsd identity could not be verified: "+err.Error())
	}
	return conn.Close()
}

// PCSDPinStatus reports, per host, whether an administrator-approved pcsd
// identity exists. Read-only: it never connects to pcsd and never counts
// legacy (pre-approval) pins.
func PCSDPinStatus(env ClusterEnv, hosts []string) map[string]bool {
	out := make(map[string]bool, len(hosts))
	if len(hosts) == 0 {
		return out
	}
	ids, _ := loadPCSDIdentities(env)
	for _, h := range hosts {
		out[h] = ids[h].SHA256 != ""
	}
	return out
}

// LegacyPCSDPins returns fingerprints recorded by earlier releases (learned on
// first use) or by older pcs in known-hosts. They are informational only and
// are never used to verify a peer; the administrator can compare them with
// the value read on the node before approving it.
func LegacyPCSDPins(env ClusterEnv) map[string]string {
	out := map[string]string{}
	for h, pemText := range knownHostsSSLCerts(env) {
		if fp := pemCertSHA256(pemText); fp != "" {
			out[h] = fp
		}
	}
	var paths []string
	if env.DataDir != "" {
		paths = append(paths, filepath.Join(env.DataDir, legacyPCSDPinsFile))
	}
	if env.PcsKnownHosts != "" {
		paths = append(paths, filepath.Join(filepath.Dir(env.PcsKnownHosts), legacyPCSDPinsKnownHosts))
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var pins map[string]string
		if json.Unmarshal(data, &pins) != nil {
			continue
		}
		for h, fp := range pins {
			if n, err := NormalizePCSDFingerprint(fp); err == nil {
				out[h] = n
			}
		}
	}
	return out
}

// knownHostsSSLCerts reads the ssl_cert field per host, tolerating every error
// because a missing or malformed file simply means "no legacy pin there".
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

func pemCertSHA256(pemText string) string {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

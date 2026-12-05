package ha

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Localhost laboratory for audit finding #8. It models what matters for the
// security property without inventing pcsd's wire protocol:
//
//   - labPeer is a TLS endpoint with its own certificate that records every
//     byte it receives on each connection, so a test can assert that a
//     password or token never reached a peer that presented another identity.
//   - fakePCSHostAuth stands in for `pcs host auth` as documented in
//     docs/runbooks/HA-CLUSTER.md: pcs resolves the host itself (or uses
//     addr=), does NOT verify pcsd's certificate, and must transmit the
//     password to the peer. What it writes is opaque; only the presence of
//     the password bytes on the wire is asserted.

type labCert struct {
	cert tls.Certificate
	fp   string
}

func newLabCert(t *testing.T, cn string) labCert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{cn},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return labCert{
		cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
		fp:   hex.EncodeToString(sum[:]),
	}
}

type labConn struct {
	servedFP string
	received []byte
}

// labPeer serves TLS on addr. pick chooses the certificate per accepted
// connection (index from 0), which models an on-path attacker that lets one
// connection through to the genuine node and answers the next one itself.
type labPeer struct {
	ln    net.Listener
	pick  func(i int) labCert
	n     atomic.Int32
	mu    sync.Mutex
	conns []*labConn
	wg    sync.WaitGroup
}

func newLabPeer(t *testing.T, addr string, pick func(i int) labCert) *labPeer {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("cannot listen on %s: %v", addr, err)
	}
	p := &labPeer{ln: ln, pick: pick}
	p.wg.Add(1)
	go p.serve()
	t.Cleanup(func() { ln.Close(); p.wg.Wait() })
	return p
}

func (p *labPeer) port() string {
	_, port, _ := net.SplitHostPort(p.ln.Addr().String())
	return port
}

func (p *labPeer) serve() {
	defer p.wg.Done()
	for {
		raw, err := p.ln.Accept()
		if err != nil {
			return
		}
		c := p.pick(int(p.n.Add(1) - 1))
		rec := &labConn{servedFP: c.fp}
		p.mu.Lock()
		p.conns = append(p.conns, rec)
		p.mu.Unlock()
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			defer raw.Close()
			tc := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{c.cert}})
			_ = tc.SetDeadline(time.Now().Add(time.Second))
			if tc.Handshake() != nil {
				return
			}
			data, _ := io.ReadAll(tc)
			p.mu.Lock()
			rec.received = data
			p.mu.Unlock()
		}()
	}
}

// leaked reports whether secret reached a connection that presented a
// certificate other than genuineFP.
func (p *labPeer) leaked(secret, genuineFP string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		if c.servedFP != genuineFP && bytes.Contains(c.received, []byte(secret)) {
			return true
		}
	}
	return false
}

func (p *labPeer) delivered(secret, fp string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		if c.servedFP == fp && bytes.Contains(c.received, []byte(secret)) {
			return true
		}
	}
	return false
}

// fakePCSHostAuth behaves like `pcs host auth` towards the network: for each
// host argument it uses addr= when given, otherwise its OWN resolver, opens
// TLS without verifying the peer and writes the password.
func fakePCSHostAuth(resolve func(host string) string, port string) func(context.Context, string, []byte, ...string) ([]byte, error) {
	return func(_ context.Context, name string, input []byte, args ...string) ([]byte, error) {
		if name != "pcs" || len(args) < 4 || args[0] != "host" || args[1] != "auth" {
			return nil, errors.New("unexpected command")
		}
		password := strings.TrimRight(string(input), "\n")
		rest := args[4:]
		for i := 0; i < len(rest); i++ {
			host := rest[i]
			dest := ""
			if i+1 < len(rest) && strings.HasPrefix(rest[i+1], "addr=") {
				dest = strings.TrimPrefix(rest[i+1], "addr=")
				i++
			} else {
				dest = resolve(host)
			}
			conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp",
				net.JoinHostPort(dest, port), &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // models pcs 0.12
			if err != nil {
				return []byte("Error: Unable to communicate with " + host), err
			}
			_, _ = conn.Write([]byte("AUTH " + host + " " + password + "\n"))
			conn.Close()
		}
		return []byte("Authorized\n"), nil
	}
}

// labPCSD is an HTTPS stand-in for pcsd built from the pcs v0.12.1 sources
// (evidence: /tmp/opencode/pcs-v0.12.1-evidence, commit 89d9bfd):
//   - POST /remote/auth (pcs/daemon/app/auth.py LegacyAuth): form fields
//     username/password; 200 with the token as body, EMPTY body when the
//     credentials are wrong.
//   - POST /remote/known_hosts_change (pcsd/remote.rb known_hosts_change):
//     form field data_json {"known_hosts_add":{name:{token,dest_list}},
//     "known_hosts_remove":[]}, authenticated by the "token" cookie
//     (pcs/daemon/app/auth.py TokenAuthProvider); 200 ” on success.
//
// It only reproduces those documented contracts. It cannot prove how a real
// pcsd stores or synchronises known-hosts; that needs a pcs 0.12 lab.
type labPCSD struct {
	srv      *httptest.Server
	cert     labCert
	user     string
	password string
	token    string // issued by /remote/auth
	cookie   string // accepted by /remote/known_hosts_change
	mode     string // "", "redirect", "huge", "badtoken", "status500"

	mu      sync.Mutex
	conns   atomic.Int32
	bodies  []string // raw request bodies (to assert where secrets went)
	cookies []string
	changes []string // data_json received
	// khPath, when set, is the known-hosts file this lab pcsd writes to, like
	// standalone pcsd does on a node without a cluster. Empty: record only.
	khPath string
}

func newLabPCSD(t *testing.T, cert labCert, user, password, token, cookie string) *labPCSD {
	t.Helper()
	p := &labPCSD{cert: cert, user: user, password: password, token: token, cookie: cookie}
	p.srv = httptest.NewUnstartedServer(http.HandlerFunc(p.handle))
	p.srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert.cert}}
	p.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	p.srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			p.conns.Add(1)
		}
	}
	p.srv.StartTLS()
	t.Cleanup(p.srv.Close)
	return p
}

func (p *labPCSD) port() string {
	u, _ := url.Parse(p.srv.URL)
	return u.Port()
}

func (p *labPCSD) handle(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	p.bodies = append(p.bodies, string(raw))
	if c, err := r.Cookie("token"); err == nil {
		p.cookies = append(p.cookies, c.Value)
	}
	p.mu.Unlock()
	form, _ := url.ParseQuery(string(raw))
	switch r.URL.Path {
	case "/remote/auth":
		switch p.mode {
		case "redirect":
			http.Redirect(w, r, "https://127.0.0.1:1/remote/auth", http.StatusFound)
			return
		case "status500":
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if form.Get("username") != p.user || form.Get("password") != p.password {
			return // pcsd: empty body on failed authentication
		}
		switch p.mode {
		case "huge":
			_, _ = w.Write([]byte(strings.Repeat("a", 4096)))
		case "badtoken":
			_, _ = w.Write([]byte("tok en;x=1"))
		default:
			_, _ = w.Write([]byte(p.token + "\n"))
		}
	case "/remote/check_host":
		if c, err := r.Cookie("token"); err != nil || c.Value != p.token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"services":{"pcsd":{"running":true,"version":"0.12.1"},` +
			`"corosync":{"running":false,"version":"3.1.9"},"pacemaker":{"running":false,"version":"3.0.1"}},` +
			`"cluster_configuration_exists":false}`))
	case "/remote/known_hosts_change":
		if c, err := r.Cookie("token"); err != nil || c.Value != p.cookie {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		p.mu.Lock()
		p.changes = append(p.changes, form.Get("data_json"))
		p.mu.Unlock()
		if err := p.persistKnownHosts(form.Get("data_json")); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (p *labPCSD) sawInBody(s string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, b := range p.bodies {
		if strings.Contains(b, s) || strings.Contains(b, url.QueryEscape(s)) {
			return true
		}
	}
	return false
}

func (p *labPCSD) sawCookie(v string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.cookies {
		if c == v {
			return true
		}
	}
	return false
}

func (p *labPCSD) knownHostsChanges() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.changes...)
}

func (c labCert) pem() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.cert.Certificate[0]})
}

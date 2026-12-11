package pve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// SSHRunner executes the file work on the Proxmox node: vma extract,
// qemu-img convert and the transfer. It authenticates with a private key and
// verifies the node's host key against known_hosts.
type SSHRunner struct {
	User            string // root
	Host            string
	Port            int
	KeyPath         string // private key readable by the WebKVM process
	KnownHostsPath  string // empty means ~/.ssh/known_hosts
	InsecureHostKey bool   // accept any host key: only for a lab, warned about
	// Password is only used while provisioning the node; a migration
	// authenticates with the key. It is never logged or stored.
	Password string

	// onHostKey, when set, sees the host key instead of the usual check; the
	// provisioning steps use it to learn and confirm the fingerprint.
	onHostKey       func(hostname string, remote net.Addr, key ssh.PublicKey)
	hostKeyMismatch bool
}

// RemoteCheck is what the node reports about the tools the migration needs.
type RemoteCheck struct {
	VMA       bool
	QEMUImg   bool
	Zstd      bool
	FreeBytes int64
	// Writable says whether WorkDir exists and the root user can write it.
	Writable bool
	WorkDir  string
}

func (r *SSHRunner) addr() string {
	port := r.Port
	if port == 0 {
		port = 22
	}
	return net.JoinHostPort(r.Host, strconv.Itoa(port))
}

func (r *SSHRunner) dial(ctx context.Context) (*ssh.Client, func(), error) {
	user := r.User
	if user == "" {
		user = "root"
	}
	var auth []ssh.AuthMethod
	if path := strings.TrimSpace(r.KeyPath); path != "" {
		keyBytes, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, fmt.Errorf("read ssh key: %w", err)
		}
		signer, err := ssh.ParsePrivateKey(keyBytes)
		if err != nil {
			return nil, nil, fmt.Errorf("parse ssh key %s: %w", path, err)
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	if r.Password != "" {
		auth = append(auth, ssh.Password(r.Password))
	}
	if len(auth) == 0 {
		return nil, nil, errors.New("an SSH private key path or a password is required")
	}

	hostKey, err := r.hostKeyCallback()
	if err != nil {
		return nil, nil, err
	}
	timeout := 15 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		if rem <= 0 {
			return nil, nil, context.DeadlineExceeded
		}
		if rem < timeout {
			timeout = rem
		}
	}
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            auth,
		HostKeyCallback: hostKey,
		Timeout:         timeout,
	}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", r.addr())
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fmt.Errorf("ssh to %s: %w", r.addr(), err)
	}

	done := make(chan struct{})
	var closeOnce sync.Once
	var client *ssh.Client
	closeConn := func() {
		closeOnce.Do(func() {
			close(done)
			if client != nil {
				_ = client.Close()
			} else {
				_ = conn.Close()
			}
		})
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	c, chans, reqs, err := ssh.NewClientConn(conn, r.addr(), cfg)
	if err != nil {
		closeConn()
		wg.Wait()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fmt.Errorf("ssh handshake with %s: %w", r.addr(), err)
	}
	client = ssh.NewClient(c, chans, reqs)
	return client, func() {
		closeConn()
		wg.Wait()
	}, nil
}

func (r *SSHRunner) hostKeyCallback() (ssh.HostKeyCallback, error) {
	if r.onHostKey != nil {
		return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			r.onHostKey(hostname, remote, key)
			return nil
		}, nil
	}
	if r.InsecureHostKey {
		return ssh.InsecureIgnoreHostKey(), nil //nolint:gosec // explicit opt-in, reported as a warning
	}
	path := strings.TrimSpace(r.KnownHostsPath)
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, errors.New("cannot locate ~/.ssh/known_hosts; set an explicit known_hosts path")
		}
		path = filepath.Join(home, ".ssh", "known_hosts")
	}
	inner, err := knownhosts.New(path)
	if err != nil {
		return nil, fmt.Errorf("host key verification needs a known_hosts entry for %s: %v (add it with ssh-keyscan, or accept the risk explicitly)", r.addr(), err)
	}
	// A known_hosts file often holds only the key type the OpenSSH client
	// negotiated, while this client may negotiate another one. Say which key
	// arrived and what to add, instead of a bare "key mismatch".
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := inner(hostname, remote, key)
		var ke *knownhosts.KeyError
		if errors.As(err, &ke) && len(ke.Want) > 0 {
			return fmt.Errorf("the node presented a %s host key with fingerprint %s that is not in %s; add it with: ssh-keyscan -t %s %s >> %s",
				key.Type(), ssh.FingerprintSHA256(key), path, key.Type(), r.Host, path)
		}
		return err
	}, nil
}

// RunScript runs a bash script on the node and returns its combined output.
// The script arrives on stdin, so nothing needs shell quoting at the call site.
func (r *SSHRunner) RunScript(ctx context.Context, script string) (string, error) {
	client, cleanup, err := r.dial(ctx)
	if err != nil {
		return "", err
	}
	defer cleanup()
	return r.runOn(ctx, client, script)
}

// RunAll runs several scripts over ONE connection. Provisioning needs four
// commands; opening a connection per command multiplies the password logins,
// and a node with fail2ban counts every rejected attempt.
func (r *SSHRunner) RunAll(ctx context.Context, scripts ...string) ([]string, error) {
	client, cleanup, err := r.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	out := make([]string, 0, len(scripts))
	for _, script := range scripts {
		o, err := r.runOn(ctx, client, script)
		if err != nil {
			return out, err
		}
		out = append(out, o)
	}
	return out, nil
}

func (r *SSHRunner) runOn(ctx context.Context, client *ssh.Client, script string) (string, error) {
	sess, err := client.NewSession()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", err
	}
	defer sess.Close()
	sess.Stdin = strings.NewReader(script)
	var out strings.Builder
	sess.Stdout = &out
	sess.Stderr = &out
	done := make(chan error, 1)
	go func() { done <- sess.Run("bash -s") }()
	select {
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGTERM)
		_ = sess.Close()
		<-done
		return out.String(), ctx.Err()
	case err := <-done:
		if err != nil {
			if ctx.Err() != nil {
				return out.String(), ctx.Err()
			}
			return out.String(), fmt.Errorf("remote command failed: %w: %s", err, snippet([]byte(out.String())))
		}
		return out.String(), nil
	}
}

func (r *SSHRunner) runExec(ctx context.Context, cmd string) (string, error) {
	client, cleanup, err := r.dial(ctx)
	if err != nil {
		return "", err
	}
	defer cleanup()
	return r.runExecOn(ctx, client, cmd)
}

func (r *SSHRunner) runExecOn(ctx context.Context, client *ssh.Client, cmd string) (string, error) {
	sess, err := client.NewSession()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", err
	}
	defer sess.Close()
	var stdout, stderr bytes.Buffer
	sess.Stdout = &stdout
	sess.Stderr = &stderr
	done := make(chan error, 1)
	go func() { done <- sess.Run(cmd) }()
	select {
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGTERM)
		_ = sess.Close()
		<-done
		return stdout.String(), ctx.Err()
	case err := <-done:
		if err != nil {
			if ctx.Err() != nil {
				return stdout.String(), ctx.Err()
			}
			combined := strings.TrimSpace(stderr.String())
			if combined == "" {
				combined = strings.TrimSpace(stdout.String())
			}
			return stdout.String(), fmt.Errorf("remote command failed: %w: %s", err, snippet([]byte(combined)))
		}
		return stdout.String(), nil
	}
}

// Check reports the tools and free space available on the node.
func (r *SSHRunner) Check(ctx context.Context) (RemoteCheck, error) {
	return r.CheckAt(ctx, "")
}

// CheckAt runs the same checks and reports the free space of dir instead of
// the default /var/tmp, so an operator who moved the working copy elsewhere
// sees the space that actually matters.
func (r *SSHRunner) CheckAt(ctx context.Context, dir string) (RemoteCheck, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		dir = "/var/tmp"
	}
	out, err := r.RunScript(ctx, fmt.Sprintf(`set -u
D=%s
printf 'vma=%%s\n' "$(command -v vma >/dev/null && echo 1 || echo 0)"
printf 'qemu-img=%%s\n' "$(command -v qemu-img >/dev/null && echo 1 || echo 0)"
printf 'zstd=%%s\n' "$(command -v zstd >/dev/null && echo 1 || echo 0)"
printf 'writable=%%s\n' "$([ -d "$D" ] && [ -w "$D" ] && echo 1 || echo 0)"
printf 'free=%%s\n' "$(df -PB1 -- "$D" 2>/dev/null | awk 'NR==2{print $4}')"
`, shellQuote(dir)))
	if err != nil {
		return RemoteCheck{}, err
	}
	var c RemoteCheck
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "vma":
			c.VMA = v == "1"
		case "qemu-img":
			c.QEMUImg = v == "1"
		case "zstd":
			c.Zstd = v == "1"
		case "writable":
			c.Writable = v == "1"
		case "free":
			c.FreeBytes, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	c.WorkDir = dir
	return c, nil
}

// Download copies one remote file to localPath.
func (r *SSHRunner) Download(ctx context.Context, remotePath, localPath string) error {
	client, cleanup, err := r.dial(ctx)
	if err != nil {
		return err
	}
	defer cleanup()
	sc, err := sftp.NewClient(client)
	if err != nil {
		return fmt.Errorf("sftp: %w", err)
	}
	defer sc.Close()
	src, err := sc.Open(remotePath)
	if err != nil {
		return fmt.Errorf("open remote %s: %w", remotePath, err)
	}
	defer src.Close()
	dst, err := os.OpenFile(localPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(localPath)
		return fmt.Errorf("transfer %s: %w", remotePath, err)
	}
	return dst.Close()
}

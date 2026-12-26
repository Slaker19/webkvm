package backupstore

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// configuredFingerprints extracts the SHA256 host-key fingerprints an
// operator has pinned for a target. Entries may be bare "SHA256:..."
// strings, "ssh-ed25519 SHA256:..." lines (as shown by a dial error or
// ssh-keygen -l) or known_hosts lines (as printed by ssh-keyscan);
// whitespace/newline separated lists are accepted.
func configuredFingerprints(known []string) map[string]bool {
	out := make(map[string]bool)
	for _, line := range pinLines(known) {
		for _, tok := range strings.Fields(line) {
			if strings.HasPrefix(tok, "SHA256:") {
				out[tok] = true
			} else if key := pinnedKey(line, tok); key != nil {
				out[ssh.FingerprintSHA256(key)] = true
			}
		}
	}
	return out
}

func pinLines(known []string) []string { return strings.Split(strings.Join(known, "\n"), "\n") }

// pinnedKey decodes the key of a known_hosts line. Comments and lines with a
// marker (@revoked, @cert-authority) do not pin a host key.
func pinnedKey(line, tok string) ssh.PublicKey {
	if line = strings.TrimSpace(line); line[0] == '#' || line[0] == '@' || !strings.HasPrefix(tok, "AAAA") {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(tok)
	if err != nil {
		return nil
	}
	key, err := ssh.ParsePublicKey(raw)
	if err != nil {
		return nil
	}
	return key
}

// pinnedKeyAlgorithms asks the server first for the key types the operator
// pinned. A server usually has several host keys and would otherwise present
// another one, which the pin rejects. Nil keeps the library's order.
func pinnedKeyAlgorithms(known []string) []string {
	var first []string
	for _, line := range pinLines(known) {
		for _, tok := range strings.Fields(line) {
			switch tok {
			case ssh.KeyAlgoED25519, "(ED25519)":
				first = append(first, ssh.KeyAlgoED25519)
			case ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
				first = append(first, tok)
			case "(ECDSA)":
				first = append(first, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521)
			case ssh.KeyAlgoRSA, "(RSA)":
				first = append(first, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA)
			}
		}
	}
	if len(first) == 0 {
		return nil
	}
	var out []string
	for _, algo := range slices.Concat(first, ssh.SupportedAlgorithms().HostKeys, []string{ssh.KeyAlgoRSA}) {
		if !slices.Contains(out, algo) {
			out = append(out, algo)
		}
	}
	return out
}

// hostKeyCallbackFor enforces the same pins for saved and unsaved targets.
// Rejection surfaces the key seen on this connection for independent verification.
func hostKeyCallbackFor(tgt Target) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		presented := ssh.FingerprintSHA256(key)
		full := key.Type() + " " + presented
		if len(tgt.KnownHosts) == 0 {
			return fmt.Errorf(
				"ssh host key of %q is not trusted: this target has no known host fingerprints configured. "+
					"Presented key: %s. Verify this fingerprint independently before adding it to the "+
					"target's known host fingerprints", hostname, full)
		}
		if configuredFingerprints(tgt.KnownHosts)[presented] {
			return nil
		}
		return fmt.Errorf(
			"ssh host key of %q does not match any configured fingerprint. Presented key: %s, expected one of %v — "+
				"refusing to connect; the server may have been reprovisioned or something is impersonating it",
			hostname, full, tgt.KnownHosts)
	}
}

// TestSFTP tests a candidate destination without saving it. A test without
// pins reports the presented fingerprint and stops before authentication.
func TestSFTP(host string, port int, username, password, keyPath, remoteDir string, knownHosts []string) (string, error) {
	tgt := Target{
		Type:       TargetSFTP,
		Host:       host,
		Port:       port,
		Username:   username,
		Path:       remoteDir,
		KnownHosts: knownHosts,
		Secret:     TargetSecret{Password: password, SSHKeyPath: keyPath},
	}
	client, conn, err := dialSFTP(tgt)
	if err != nil {
		return "", err
	}
	defer client.Close()
	defer conn.Close()
	if remoteDir != "" {
		if err := client.MkdirAll(remoteDir); err != nil {
			return "", fmt.Errorf("remote directory %s not usable: %w", remoteDir, err)
		}
		return "connected; remote directory ready", nil
	}
	return "connected", nil
}

// dialSFTP opens an SSH connection to the remote target and returns
// an SFTP client. Authentication uses the stored password when
// present, otherwise the SSH private key at SSHKeyPath. A short
// connect timeout keeps a dead host from hanging the UI.
func dialSFTP(tgt Target) (*sftp.Client, *ssh.Client, error) {
	if tgt.Type != TargetSFTP {
		return nil, nil, fmt.Errorf("target %q is not an sftp target", tgt.ID)
	}
	if tgt.Host == "" || tgt.Username == "" {
		return nil, nil, errors.New("sftp target is missing host or username")
	}
	port := tgt.Port
	if port == 0 {
		port = 22
	}
	var authMethods []ssh.AuthMethod
	// With no pins this is a fingerprint probe: the callback always
	// rejects, so the probe needs no credentials or private key file.
	if len(tgt.KnownHosts) != 0 {
		var err error
		authMethods, err = sftpAuthMethods(tgt.Secret)
		if err != nil {
			return nil, nil, err
		}
	}
	cfg := &ssh.ClientConfig{
		User: tgt.Username,
		Auth: authMethods,
		// Strict known-host validation (V13-BCK-05): the presented
		// key must match the target's configured fingerprints, or the
		// dial fails and surfaces the server's fingerprint so the
		// operator can authorize it explicitly. No trust-on-first-use.
		HostKeyCallback:   hostKeyCallbackFor(tgt),
		HostKeyAlgorithms: pinnedKeyAlgorithms(tgt.KnownHosts),
		Timeout:           15 * time.Second,
	}
	addr := fmt.Sprintf("%s:%d", tgt.Host, port)
	conn, err := ssh.Dial("tcp", addr, cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("ssh %s: %w", addr, err)
	}
	client, err := sftp.NewClient(conn)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("sftp %s: %w", addr, err)
	}
	return client, conn, nil
}

func sftpAuthMethods(sec TargetSecret) ([]ssh.AuthMethod, error) {
	if sec.Password != "" {
		return []ssh.AuthMethod{ssh.Password(sec.Password)}, nil
	}
	if sec.SSHKeyPath != "" {
		cleanedKeyPath := filepath.Clean(sec.SSHKeyPath)
		if !filepath.IsAbs(cleanedKeyPath) || strings.Contains(cleanedKeyPath, "..") {
			return nil, fmt.Errorf("invalid ssh key path %q", sec.SSHKeyPath)
		}
		key, err := os.ReadFile(cleanedKeyPath)
		if err != nil {
			return nil, fmt.Errorf("read ssh key %s: %w", sec.SSHKeyPath, err)
		}
		signer, err := ssh.ParsePrivateKey(key)
		if err != nil {
			return nil, fmt.Errorf("parse ssh key %s: %w", sec.SSHKeyPath, err)
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	}
	return nil, errors.New("sftp target has no password or ssh key configured")
}

// remoteJoin joins a filename to the target's remote directory.
func remoteJoin(tgt Target, name string) string {
	return strings.TrimSuffix(tgt.Path, "/") + "/" + name
}

// sftpList returns the backup archives in the target's remote
// directory, newest first. Mirrors ListBackupsOnTarget's filtering.
func sftpList(tgt Target) ([]BackupFile, error) {
	client, conn, err := dialSFTP(tgt)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	defer conn.Close()

	infos, err := client.ReadDir(tgt.Path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]BackupFile, 0, len(infos))
	for _, info := range infos {
		if info.IsDir() {
			continue
		}
		name := info.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if !strings.HasSuffix(name, ".tar.gz") && !strings.HasSuffix(name, ".tar.zst") && !strings.HasSuffix(name, ".qcow2") {
			continue
		}
		out = append(out, BackupFile{
			TargetID: tgt.ID,
			Filename: name,
			Size:     info.Size(),
			Modified: info.ModTime().UTC(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Modified.After(out[j].Modified) })
	return out, nil
}

// sftpVerify streams the remote file through sha256, matching
// VerifyBackup's semantics without downloading it to disk.
func sftpVerify(tgt Target, filename string) (BackupFile, error) {
	client, conn, err := dialSFTP(tgt)
	if err != nil {
		return BackupFile{}, err
	}
	defer client.Close()
	defer conn.Close()

	f, err := client.Open(remoteJoin(tgt, filename))
	if err != nil {
		return BackupFile{}, err
	}
	defer f.Close()
	h := sha256.New()
	// V13-BCK-04: stream straight from the remote file into the hash —
	// the archive never touches local disk and never loads into RAM.
	// io.Copy also propagates a mid-stream read error (a manual read
	// loop used to swallow it and return a truncated checksum).
	if _, err := io.Copy(h, f); err != nil {
		return BackupFile{}, fmt.Errorf("sftp read %s: %w", filename, err)
	}
	info, err := f.Stat()
	if err != nil {
		return BackupFile{}, err
	}
	return BackupFile{
		TargetID: tgt.ID,
		Filename: filename,
		Size:     info.Size(),
		Modified: info.ModTime().UTC(),
		Sha256:   hex.EncodeToString(h.Sum(nil)),
	}, nil
}

// sftpDelete removes a single archive from the remote directory.
func sftpDelete(tgt Target, filename string) error {
	if !ValidBackupFilename(filename) {
		return fmt.Errorf("invalid filename %q", filename)
	}
	client, conn, err := dialSFTP(tgt)
	if err != nil {
		return err
	}
	defer client.Close()
	defer conn.Close()
	if err := client.Remove(remoteJoin(tgt, filename)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return os.ErrNotExist
		}
		return err
	}
	return nil
}

// sftpDeleteRun removes every archive in a backup run from the
// remote directory.
func sftpDeleteRun(tgt Target, runSuffix string) (int, error) {
	if !isRunSuffix(runSuffix) {
		return 0, fmt.Errorf("invalid run suffix %q", runSuffix)
	}
	client, conn, err := dialSFTP(tgt)
	if err != nil {
		return 0, err
	}
	defer client.Close()
	defer conn.Close()
	infos, err := client.ReadDir(tgt.Path)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, info := range infos {
		if info.IsDir() || runSuffixFromFilename(info.Name()) != runSuffix {
			continue
		}
		if err := client.Remove(remoteJoin(tgt, info.Name())); err == nil {
			removed++
		} else if !os.IsNotExist(err) {
			return removed, fmt.Errorf("sftp delete %s: %w", info.Name(), err)
		}
	}
	return removed, nil
}

// StageFileForRestore downloads a single archive from a remote
// target into a staging directory and returns its local path plus a
// cleanup function. Used by RestoreAsVM, which needs a local file to
// feed into the libvirt import path. The caller MUST invoke the
// returned cleanup once done (it is nil when tgt is not SFTP).
func StageFileForRestore(tgt Target, filename string, dataDir string) (localPath string, size int64, cleanup func(), err error) {
	switch tgt.Type {
	case TargetSFTP:
		// (sftp branch below)
	case TargetS3:
		return s3StageFileForRestore(tgt, filename, dataDir)
	}
	if tgt.Type != TargetSFTP {
		return "", 0, nil, nil
	}
	if !ValidBackupFilename(filename) {
		return "", 0, nil, fmt.Errorf("invalid filename %q", filename)
	}
	dir := filepath.Join(dataDir, stagingName, tgt.ID+"-"+randHex(4))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", 0, nil, err
	}
	client, conn, err := dialSFTP(tgt)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", 0, nil, err
	}
	defer client.Close()
	defer conn.Close()
	src, err := client.Open(remoteJoin(tgt, filename))
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", 0, nil, err
	}
	info, err := src.Stat()
	if err != nil {
		_ = src.Close()
		_ = os.RemoveAll(dir)
		return "", 0, nil, err
	}
	if err := checkSpace(dir, info.Size()); err != nil {
		src.Close()
		os.RemoveAll(dir)
		return "", 0, nil, err
	}
	local := filepath.Join(dir, filename)
	dst, err := os.Create(local)
	if err != nil {
		_ = src.Close()
		_ = os.RemoveAll(dir)
		return "", 0, nil, err
	}
	_, cErr := io.Copy(dst, src)
	clErr := dst.Close()
	_ = src.Close()
	if cErr != nil || clErr != nil {
		_ = os.RemoveAll(dir)
		return "", 0, nil, errOr(cErr, clErr)
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	return local, info.Size(), cleanup, nil
}

// uploadSFTPRun copies every file produced by a run (all in
// localDir) up to the target's remote directory. The remote
// directory is created if missing.
func uploadSFTPRun(tgt Target, localDir string, files []JobFile) (int64, error) {
	client, conn, err := dialSFTP(tgt)
	if err != nil {
		return 0, err
	}
	defer client.Close()
	defer conn.Close()
	if err := client.MkdirAll(tgt.Path); err != nil {
		return 0, fmt.Errorf("mkdir remote %s: %w", tgt.Path, err)
	}
	put := func(name string, src *os.File) (int64, error) {
		dst, err := client.Create(remoteJoin(tgt, name))
		if err != nil {
			return 0, err
		}
		n, cErr := io.Copy(dst, src)
		return n, errOr(cErr, dst.Close())
	}
	return uploadRemoteRun(localDir, files, put, func(name string) error {
		return client.Remove(remoteJoin(tgt, name))
	}, func() error {
		src, err := os.Open(filepath.Join(localDir, configGlobalRel))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		defer src.Close()
		if err := client.MkdirAll(tgt.Path + "/config"); err != nil {
			return err
		}
		if _, err := put(configGlobalRel, src); err != nil {
			return fmt.Errorf("upload latest config: %w", err)
		}
		return nil
	})
}

func errOr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// stageSFTPFiles downloads a run (or an explicit list) from the
// remote target into a staging directory under dataDir. It returns
// the staging dir and the local filenames (sorted). The caller is
// responsible for os.RemoveAll(staging).
func stageSFTPFiles(tgt Target, runSuffix string, filenames []string, dataDir string) (string, []string, error) {
	if runSuffix == "" && len(filenames) == 0 {
		return "", nil, errors.New("stage: must specify run or filenames")
	}
	client, conn, err := dialSFTP(tgt)
	if err != nil {
		return "", nil, err
	}
	defer client.Close()
	defer conn.Close()

	infos, err := client.ReadDir(tgt.Path)
	if err != nil && !os.IsNotExist(err) {
		return "", nil, err
	}
	sizes := map[string]int64{}
	var available []string
	for _, info := range infos {
		if !info.IsDir() {
			sizes[info.Name()] = info.Size()
			available = append(available, info.Name())
		}
	}
	picks, err := selectRemoteRestoreFiles(runSuffix, filenames, available)
	if err != nil {
		return "", nil, err
	}
	staging := filepath.Join(dataDir, stagingName, tgt.ID+"-"+randHex(4))
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return "", nil, err
	}
	if err := checkSelectedSpace(staging, picks, sizes); err != nil {
		os.RemoveAll(staging)
		return "", nil, err
	}
	for _, name := range picks {
		src, err := client.Open(remoteJoin(tgt, name))
		if err != nil {
			_ = os.RemoveAll(staging)
			return "", nil, err
		}
		dst, err := os.Create(filepath.Join(staging, name))
		if err != nil {
			_ = src.Close()
			_ = os.RemoveAll(staging)
			return "", nil, err
		}
		_, cErr := io.Copy(dst, src)
		clErr := dst.Close()
		_ = src.Close()
		if cErr != nil || clErr != nil {
			_ = os.RemoveAll(staging)
			return "", nil, errOr(cErr, clErr)
		}
	}
	slog.Debug("backup_staged_sftp", "target", tgt.ID, "files", len(picks), "staging", staging)
	return staging, picks, nil
}

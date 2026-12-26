package backupstore

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"webkvm/internal/backupcrypt"
)

// archiveSink is where a run writes one archive: the file itself, or the
// file behind the encryption of the target.
type archiveSink struct {
	io.Writer
	enc *backupcrypt.Writer
}

func newArchiveSink(f io.Writer, tgt Target) (archiveSink, error) {
	// PBS encrypts on its own client.
	if tgt.Type == TargetPBS || tgt.Secret.EncryptionKey == "" {
		return archiveSink{Writer: f}, nil
	}
	enc, err := backupcrypt.NewWriter(f, tgt.Secret.EncryptionKey)
	if err != nil {
		return archiveSink{}, fmt.Errorf("encrypt archive: %w", err)
	}
	return archiveSink{Writer: enc, enc: enc}, nil
}

// finish writes the end of the archive and returns its size on disk; plain is
// the size when there is no encryption.
func (s archiveSink) finish(plain int64) (int64, error) {
	if s.enc == nil {
		return plain, nil
	}
	if err := s.enc.Close(); err != nil {
		return 0, fmt.Errorf("encrypt archive: %w", err)
	}
	return s.enc.Size(), nil
}

func (r *Runner) writeSealedConfig(ctx context.Context, f io.Writer, tgt Target) (int64, error) {
	sealed, err := newArchiveSink(f, tgt)
	if err != nil {
		return 0, err
	}
	size, err := r.writeConfigArchive(ctx, sealed, tgt)
	if err != nil {
		return 0, err
	}
	return sealed.finish(size)
}

func (t Target) passphrases() []string {
	return append([]string{t.Secret.EncryptionKey}, t.Secret.PreviousKeys...)
}

// openArchive opens a local archive of the target, decrypting it if needed.
func openArchive(path string, tgt Target) (io.ReadCloser, error) {
	rc, _, err := backupcrypt.Open(path, tgt.passphrases()...)
	return rc, err
}

// OpenArchive reads a local archive of the target, decrypting it if needed.
func OpenArchive(tgt Target, path string) (io.ReadCloser, error) { return openArchive(path, tgt) }

// PrivateStaging creates a directory for plain data taken out of a backup.
// What a dead process leaves behind is removed at the next start.
func PrivateStaging(tgt Target, dataDir string) (dir string, cleanup func(), err error) {
	dir = filepath.Join(dataDir, stagingName, tgt.ID+"-plain-"+randHex(4))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", func() {}, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

// PlainArchive returns the path of the archive in the clear, for the importers
// that need a file they can seek. An encrypted archive is decrypted into a
// private directory under dataDir that cleanup removes; any other archive is
// returned as it is.
func PlainArchive(tgt Target, path, dataDir string) (plain string, cleanup func(), err error) {
	none := func() {}
	f, err := os.Open(path)
	if err != nil {
		return "", none, err
	}
	encrypted, err := backupcrypt.IsEncrypted(f)
	info, serr := f.Stat()
	_ = f.Close()
	if err != nil {
		return "", none, err
	}
	if serr != nil {
		return "", none, serr
	}
	if !encrypted {
		return path, none, nil
	}
	dir, cleanup, err := PrivateStaging(tgt, dataDir)
	if err != nil {
		return "", none, err
	}
	if err := checkSpace(dir, info.Size()); err != nil {
		cleanup()
		return "", none, err
	}
	plain = filepath.Join(dir, filepath.Base(path))
	if err := backupcrypt.DecryptFile(path, plain, tgt.passphrases()...); err != nil {
		cleanup()
		return "", none, err
	}
	return plain, cleanup, nil
}

// stagingName is the directory under dataDir for what a run or a restore only
// needs while it works.
const stagingName = "backup-staging"

var processStart = time.Now()

// removeStaging deletes what a process that died in the middle of a backup or a
// restore left behind: up to a whole run, sometimes decrypted.
func removeStaging(dataDir string) {
	dir := filepath.Join(dataDir, stagingName)
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.ModTime().Before(processStart) {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

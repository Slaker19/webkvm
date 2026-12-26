// Package backupfiles reads single files out of a backup archive without
// restoring the instance.
//
// A container archive holds its root filesystem as plain tar members, so it is
// indexed and read directly. A VM archive holds disk images: they are staged
// and opened read-only inside the libguestfs appliance, a small VM, because a
// filesystem written by a guest must never be mounted by the host kernel.
package backupfiles

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"

	"webkvm/internal/sysutil"
)

var (
	// ErrNoGuestfs means the host lacks the tools to read disk images.
	ErrNoGuestfs = errors.New("reading files from a VM backup needs guestfish on this host (package libguestfs-tools or guestfs-tools)")
	// ErrNoFilesystem means no readable filesystem was found on the disks.
	ErrNoFilesystem = errors.New("no readable filesystem was found in this backup (encrypted or unformatted disks cannot be opened)")
	// ErrUnsupported means the archive has neither disks nor a file tree.
	ErrUnsupported = errors.New("this backup does not contain files that can be browsed")
	// ErrNotFound means the path does not exist in the backup.
	ErrNotFound = errors.New("path not found in this backup")
	// ErrNoSpace means the staging area ran out of room.
	ErrNoSpace = errors.New("not enough free space to read this backup")
)

// Entry kinds.
const (
	TypeDir   = "dir"
	TypeFile  = "file"
	TypeLink  = "link"
	TypeOther = "other"
)

// MaxEntries caps one directory listing.
const MaxEntries = 5000

// Entry is one name in a directory. Size is -1 when unknown.
type Entry struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified,omitempty"`
}

// Tree is an opened backup.
type Tree interface {
	// List returns a directory, sorted, and whether it was cut at MaxEntries.
	List(ctx context.Context, dir string) (entries []Entry, truncated bool, err error)
	// Fetch writes a file, or a directory as a tar, to dest (a new file) and
	// reports which of the two it was.
	Fetch(ctx context.Context, name, dest string) (isDir bool, err error)
	// NeedsArchive tells whether the archive must stay in place while the tree
	// is in use.
	NeedsArchive() bool
	Close()
}

// Clean turns what a client sent into an absolute path inside the backup.
func Clean(p string) (string, error) {
	if strings.ContainsRune(p, 0) {
		return "", ErrNotFound
	}
	return path.Clean("/" + p), nil
}

// OpenFunc returns the archive as stored (compressed, already decrypted). It
// is called again for every pass over the archive.
type OpenFunc func() (io.ReadCloser, error)

type tarStream struct {
	*tar.Reader
	closers []func()
}

func (s *tarStream) Close() {
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
}

func openTar(open OpenFunc, name string) (*tarStream, error) {
	raw, err := open()
	if err != nil {
		return nil, err
	}
	s := &tarStream{closers: []func(){func() { _ = raw.Close() }}}
	var plain io.Reader
	switch {
	case strings.HasSuffix(name, ".tar.gz"):
		gz, err := gzip.NewReader(raw)
		if err != nil {
			s.Close()
			return nil, fmt.Errorf("open gzip stream: %w", err)
		}
		s.closers = append(s.closers, func() { _ = gz.Close() })
		plain = gz
	case strings.HasSuffix(name, ".tar.zst"):
		zr, err := zstd.NewReader(raw)
		if err != nil {
			s.Close()
			return nil, fmt.Errorf("open zstd stream: %w", err)
		}
		s.closers = append(s.closers, zr.Close)
		plain = zr
	default:
		s.Close()
		return nil, ErrUnsupported
	}
	s.Reader = tar.NewReader(plain)
	return s, nil
}

// Open reads the archive and returns its file tree. dir is a private, empty
// directory for disk images; it is not removed by Close.
func Open(ctx context.Context, open OpenFunc, name, dir string, runner sysutil.CommandRunner) (Tree, error) {
	s, err := openTar(open, name)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	for {
		hdr, err := s.Next()
		if errors.Is(err, io.EOF) {
			return nil, ErrUnsupported
		}
		if err != nil {
			return nil, fmt.Errorf("read archive: %w", err)
		}
		member := strings.TrimPrefix(path.Clean("/"+hdr.Name), "/")
		switch {
		case member == "domain.xml":
			xml, err := io.ReadAll(io.LimitReader(s, 8<<20))
			if err != nil {
				return nil, fmt.Errorf("read domain.xml: %w", err)
			}
			return openDisks(ctx, s, xml, dir, runner)
		case member == "backup" || strings.HasPrefix(member, "backup/"):
			return indexContainer(ctx, open, name)
		}
	}
}

// minFree is what staging must leave free on the filesystem of the data dir.
const minFree = 1 << 30

func checkFree(dir string, need int64) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return nil // no verdict: the write itself will tell
	}
	if int64(st.Bavail)*st.Bsize < need+minFree {
		return ErrNoSpace
	}
	return nil
}

// copySparse writes r to dest skipping blocks of zeros, and stops before the
// filesystem is full.
func copySparse(ctx context.Context, dest string, r io.Reader) error {
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 1<<20)
	zero := make([]byte, 1<<20)
	var size, sinceCheck int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			if string(buf[:n]) != string(zero[:n]) {
				if sinceCheck += int64(n); sinceCheck >= 64<<20 || size == 0 {
					sinceCheck = 0
					if err := checkFree(filepath.Dir(dest), 0); err != nil {
						return err
					}
				}
				if _, err := f.WriteAt(buf[:n], size); err != nil {
					return err
				}
			}
			size += int64(n)
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	if err := f.Truncate(size); err != nil {
		return err
	}
	return f.Close()
}

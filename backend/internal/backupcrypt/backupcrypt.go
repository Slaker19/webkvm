// Package backupcrypt encrypts backup archives with a passphrase.
//
// File layout: a 32-byte header (magic, scrypt cost, salt, nonce prefix) and
// then 64 KiB chunks sealed with AES-256-GCM. Each nonce carries the chunk
// number and whether it is the last one, and the header is authenticated with
// every chunk, so reordering, truncating or editing a file is detected. This
// is the STREAM construction used by age and Tink. The key is derived per
// file: scrypt(passphrase, salt).
//
// It has no dependency on the rest of WebKVM so that the CLI can open an
// archive on a machine that has nothing else installed.
package backupcrypt

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/crypto/scrypt"
)

const (
	magic      = "WKVMENC1"
	saltLen    = 16
	prefixLen  = 7
	headerLen  = len(magic) + 1 + saltLen + prefixLen
	chunkLen   = 64 << 10
	tagLen     = 16
	defaultLog = 15 // 32 MiB of memory per file
	// maxLog bounds the memory a crafted header can make us use.
	maxLog = 20

	// MinPassphrase is the shortest passphrase accepted for new archives.
	MinPassphrase = 12
)

var (
	// ErrPassphrase means no passphrase opens the archive (or its beginning
	// is damaged: the two cannot be told apart).
	ErrPassphrase = errors.New("the encryption passphrase does not open this archive")
	// ErrNoPassphrase means the archive is encrypted and none was given.
	ErrNoPassphrase = errors.New("this archive is encrypted and the destination has no passphrase")
	// ErrCorrupt means the archive is damaged or was tampered with.
	ErrCorrupt = errors.New("the encrypted archive is damaged or incomplete")
)

func newAEAD(passphrase string, header []byte) (cipher.AEAD, error) {
	logN := int(header[len(magic)])
	if logN < 10 || logN > maxLog {
		return nil, ErrCorrupt
	}
	salt := header[len(magic)+1 : len(magic)+1+saltLen]
	key, err := scrypt.Key([]byte(passphrase), salt, 1<<logN, 8, 1, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func nonceFor(header []byte, counter uint32, last bool) []byte {
	nonce := make([]byte, 0, prefixLen+5)
	nonce = append(nonce, header[headerLen-prefixLen:]...)
	nonce = binary.BigEndian.AppendUint32(nonce, counter)
	if last {
		return append(nonce, 1)
	}
	return append(nonce, 0)
}

// Writer encrypts what it is given. Close writes the final chunk; an archive
// whose Writer was not closed does not open.
type Writer struct {
	w       io.Writer
	aead    cipher.AEAD
	header  []byte
	buf     []byte
	out     []byte
	counter uint32
	written int64
	err     error
}

// NewWriter writes the header to w and returns the encrypting writer.
func NewWriter(w io.Writer, passphrase string) (*Writer, error) {
	return newWriter(w, passphrase, defaultLog)
}

func newWriter(w io.Writer, passphrase string, logN byte) (*Writer, error) {
	if passphrase == "" {
		return nil, ErrNoPassphrase
	}
	header := make([]byte, headerLen)
	copy(header, magic)
	header[len(magic)] = logN
	if _, err := rand.Read(header[len(magic)+1:]); err != nil {
		return nil, err
	}
	aead, err := newAEAD(passphrase, header)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(header); err != nil {
		return nil, err
	}
	return &Writer{w: w, aead: aead, header: header, buf: make([]byte, 0, chunkLen), written: int64(headerLen)}, nil
}

func (e *Writer) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		if e.err != nil {
			return total - len(p), e.err
		}
		// A full buffer is only sealed once more data arrives: until then it
		// could be the last chunk.
		if len(e.buf) == chunkLen {
			e.seal(false)
			continue
		}
		n := min(chunkLen-len(e.buf), len(p))
		e.buf = append(e.buf, p[:n]...)
		p = p[n:]
	}
	return total, e.err
}

func (e *Writer) seal(last bool) {
	if e.counter == ^uint32(0) {
		e.err = errors.New("archive too large to encrypt")
		return
	}
	e.out = e.aead.Seal(e.out[:0], nonceFor(e.header, e.counter, last), e.buf, e.header)
	e.counter++
	e.buf = e.buf[:0]
	n, err := e.w.Write(e.out)
	e.written += int64(n)
	e.err = err
}

// Close seals the last chunk. It does not close the underlying writer.
func (e *Writer) Close() error {
	if e.err != nil {
		return e.err
	}
	e.seal(true)
	if e.err != nil {
		return e.err
	}
	e.err = errors.New("write after close")
	return nil
}

// Size is the number of bytes written so far, header included.
func (e *Writer) Size() int64 { return e.written }

type reader struct {
	r       *bufio.Reader
	aead    cipher.AEAD
	header  []byte
	in      []byte
	plain   []byte
	counter uint32
	done    bool
	err     error
}

// IsEncrypted reports whether r starts like an encrypted archive.
func IsEncrypted(r io.ReaderAt) (bool, error) {
	b := make([]byte, len(magic))
	n, err := r.ReadAt(b, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return n == len(magic) && string(b) == magic, nil
}

// NewReader decrypts r, trying the passphrases in order. The first chunk is
// opened here, so a wrong passphrase fails before any output.
func NewReader(r io.Reader, passphrases ...string) (io.Reader, error) {
	header := make([]byte, headerLen)
	if _, err := io.ReadFull(r, header); err != nil || !bytes.HasPrefix(header, []byte(magic)) {
		return nil, ErrCorrupt
	}
	d := &reader{r: bufio.NewReaderSize(r, chunkLen+tagLen+1), header: header, in: make([]byte, chunkLen+tagLen)}
	chunk, last, err := d.chunk()
	if err != nil {
		return nil, err
	}
	tried := false
	for _, p := range passphrases {
		if p == "" {
			continue
		}
		tried = true
		aead, err := newAEAD(p, header)
		if err != nil {
			return nil, err
		}
		if plain, err := aead.Open(nil, nonceFor(header, 0, last), chunk, header); err == nil {
			d.aead, d.plain, d.done, d.counter = aead, plain, last, 1
			return d, nil
		}
	}
	if !tried {
		return nil, ErrNoPassphrase
	}
	return nil, ErrPassphrase
}

// chunk reads the next sealed chunk and whether the file ends after it.
func (d *reader) chunk() ([]byte, bool, error) {
	n, err := io.ReadFull(d.r, d.in)
	switch {
	case errors.Is(err, io.EOF), n > 0 && n < tagLen:
		return nil, false, ErrCorrupt // the last chunk was never written
	case errors.Is(err, io.ErrUnexpectedEOF):
		return d.in[:n], true, nil
	case err != nil:
		return nil, false, err
	}
	_, err = d.r.Peek(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	return d.in, err != nil, nil
}

func (d *reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(d.plain) == 0 {
		if d.err != nil {
			return 0, d.err
		}
		if d.done {
			return 0, io.EOF
		}
		chunk, last, err := d.chunk()
		if err != nil {
			d.err = err
			return 0, err
		}
		d.plain, err = d.aead.Open(chunk[:0], nonceFor(d.header, d.counter, last), chunk, d.header)
		if err != nil {
			d.err = ErrCorrupt
			return 0, d.err
		}
		d.counter++
		d.done = last
	}
	n := copy(p, d.plain)
	d.plain = d.plain[n:]
	return n, nil
}

type fileReader struct {
	io.Reader
	f *os.File
}

func (r fileReader) Close() error { return r.f.Close() }

// Open opens an archive, decrypting it when it is encrypted.
func Open(path string, passphrases ...string) (rc io.ReadCloser, encrypted bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	encrypted, err = IsEncrypted(f)
	if err != nil || !encrypted {
		if err != nil {
			_ = f.Close()
			return nil, false, err
		}
		return f, false, nil
	}
	r, err := NewReader(f, passphrases...)
	if err != nil {
		_ = f.Close()
		return nil, true, err
	}
	return fileReader{r, f}, true, nil
}

// DecryptFile writes the plain archive to dst (created with mode 0600; it
// must not exist). A failed run leaves nothing behind.
func DecryptFile(src, dst string, passphrases ...string) (err error) {
	in, encrypted, err := Open(src, passphrases...)
	if err != nil {
		return err
	}
	defer in.Close()
	if !encrypted {
		return fmt.Errorf("%s is not encrypted", src)
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

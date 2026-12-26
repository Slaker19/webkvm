package backupcrypt

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"
)

const pass = "correct horse battery"

func seal(t *testing.T, plain []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := newWriter(&out, pass, 10)
	if err != nil {
		t.Fatal(err)
	}
	// Uneven writes: chunk limits must not depend on the caller.
	for p := plain; len(p) > 0; {
		n := min(len(p), 7777)
		if _, err := w.Write(p[:n]); err != nil {
			t.Fatal(err)
		}
		p = p[n:]
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if w.Size() != int64(out.Len()) {
		t.Fatalf("Size() = %d, wrote %d", w.Size(), out.Len())
	}
	return out.Bytes()
}

func open(b []byte, passphrases ...string) ([]byte, error) {
	r, err := NewReader(bytes.NewReader(b), passphrases...)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(iotest.HalfReader(r))
}

func TestRoundTrip(t *testing.T) {
	src := rand.New(rand.NewSource(1))
	for _, size := range []int{0, 1, chunkLen - 1, chunkLen, chunkLen + 1, 2 * chunkLen, 3*chunkLen + 5} {
		plain := make([]byte, size)
		src.Read(plain)
		got, err := open(seal(t, plain), "an older passphrase", pass)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("size %d: err=%v equal=%v", size, err, bytes.Equal(got, plain))
		}
	}
}

func TestDamageIsDetected(t *testing.T) {
	const sealed = chunkLen + tagLen
	plain := bytes.Repeat([]byte("webkvm "), 30000)
	good := seal(t, plain)
	swap := bytes.Clone(good)
	copy(swap[headerLen:], good[headerLen+sealed:headerLen+2*sealed])
	copy(swap[headerLen+sealed:], good[headerLen:headerLen+sealed])
	flip := func(at int) []byte { b := bytes.Clone(good); b[at] ^= 1; return b }
	for name, b := range map[string][]byte{
		"cut mid chunk":     good[:len(good)-1],
		"cut at a boundary": good[:headerLen+sealed],
		"only header":       good[:headerLen],
		"cut header":        good[:headerLen-1],
		"empty":             nil,
		"swapped chunks":    swap,
		"extra data":        append(bytes.Clone(good), 0),
		"bit in salt":       flip(len(magic) + 1),
		"bit in nonce":      flip(headerLen - 1),
		"bit in body":       flip(headerLen + sealed + 9),
		"bit in tag":        flip(len(good) - 1),
		"huge scrypt cost":  func() []byte { b := bytes.Clone(good); b[len(magic)] = 63; return b }(),
	} {
		if got, err := open(b, pass); err == nil {
			t.Errorf("%s: opened without error (%d bytes)", name, len(got))
		} else if !bytes.HasPrefix(plain, got) {
			t.Errorf("%s: returned bytes that were never written", name)
		}
	}
}

func TestPassphraseErrors(t *testing.T) {
	b := seal(t, []byte("x"))
	if _, err := open(b, "wrong"); !errors.Is(err, ErrPassphrase) {
		t.Errorf("wrong passphrase: %v", err)
	}
	if _, err := open(b, "", ""); !errors.Is(err, ErrNoPassphrase) {
		t.Errorf("no passphrase: %v", err)
	}
	if _, err := NewWriter(io.Discard, ""); err == nil {
		t.Error("an empty passphrase must be refused")
	}
}

func TestOpenAndDecryptFile(t *testing.T) {
	dir := t.TempDir()
	enc, plain, out := filepath.Join(dir, "enc"), filepath.Join(dir, "plain"), filepath.Join(dir, "out")
	_ = os.WriteFile(enc, seal(t, []byte("hello")), 0o600)
	_ = os.WriteFile(plain, []byte("hi"), 0o600)
	r, encrypted, err := Open(plain)
	if err != nil || encrypted {
		t.Fatalf("plain file: encrypted=%v err=%v", encrypted, err)
	}
	defer r.Close()
	if b, _ := io.ReadAll(r); string(b) != "hi" {
		t.Fatalf("plain file read as %q", b)
	}
	if err := DecryptFile(enc, out, "bad"); err == nil {
		t.Fatal("wrong passphrase accepted")
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a failed run left an output file")
	}
	if err := DecryptFile(enc, out, pass); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); string(b) != "hello" {
		t.Fatalf("decrypted to %q", b)
	}
	if err := DecryptFile(enc, out, pass); err == nil {
		t.Fatal("must not overwrite an existing file")
	}
}

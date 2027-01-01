package api

import (
	"bytes"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"

	"webkvm/internal/compute"
)

func TestSerialProxyStreamsRawNonUTF8BytesAsBinary(t *testing.T) {
	st := &fakeStream{in: make(chan []byte, 4), sent: make(chan []byte, 4), closed: make(chan struct{})}
	h := &Handler{compute: &fakeConsoleBackend{stream: st}}

	r := chi.NewRouter()
	r.Get("/api/vms/{id}/serial", h.SerialProxy)
	ts := httptest.NewServer(r)
	t.Cleanup(ts.Close)

	ws, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/api/vms/v1/serial", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	defer ws.Close()

	// BIOS/boot bytes that are not UTF-8 plus a multibyte rune split across two Recvs.
	chunks := [][]byte{
		{0xff, 0xfe, 0x80},
		[]byte{'a', 0xc3},
		{0xa9},
	}
	for _, c := range chunks {
		st.in <- c
	}

	var got []byte
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for len(got) < 5 {
		mt, m, err := ws.ReadMessage()
		if err != nil {
			t.Fatalf("serial WS closed on non-UTF-8 stream: %v", err)
		}
		if mt != websocket.BinaryMessage {
			t.Fatalf("serial frame type = %d, want BinaryMessage (%d)", mt, websocket.BinaryMessage)
		}
		got = append(got, m...)
	}
	want := []byte{0xff, 0xfe, 0x80, 'a', 0xc3}
	if !bytes.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

type countingSerialStream struct {
	in      chan []byte
	sent    chan []byte
	closed  chan struct{}
	once    sync.Once
	finishN atomic.Int32
	freeN   atomic.Int32
}

func newCountingSerialStream() *countingSerialStream {
	return &countingSerialStream{in: make(chan []byte, 16), sent: make(chan []byte, 16), closed: make(chan struct{})}
}

func (s *countingSerialStream) Recv(buf []byte) (int, error) {
	select {
	case b := <-s.in:
		return copy(buf, b), nil
	case <-s.closed:
		return 0, io.EOF
	}
}
func (s *countingSerialStream) Send(b []byte) (int, error) {
	select {
	case s.sent <- append([]byte(nil), b...):
	default:
	}
	return len(b), nil
}
func (s *countingSerialStream) Finish() error {
	s.finishN.Add(1)
	s.once.Do(func() { close(s.closed) })
	return nil
}
func (s *countingSerialStream) Free() { s.freeN.Add(1) }

type seqSerialBackend struct {
	compute.Backend
	mu      sync.Mutex
	streams []*countingSerialStream
	calls   int
}

func (b *seqSerialBackend) OpenSerialConsole(string) (compute.ConsoleStream, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls++
	if b.calls <= len(b.streams) {
		return b.streams[b.calls-1], nil
	}
	return b.streams[len(b.streams)-1], nil
}

func TestSerialProxyReconnectsAfterRebootWithoutDuplicateReadersOrFinish(t *testing.T) {
	st1, st2 := newCountingSerialStream(), newCountingSerialStream()
	be := &seqSerialBackend{streams: []*countingSerialStream{st1, st2}}
	h := &Handler{compute: be}

	r := chi.NewRouter()
	r.Get("/api/vms/{id}/serial", h.SerialProxy)
	ts := httptest.NewServer(r)
	t.Cleanup(ts.Close)

	ws, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/api/vms/v1/serial", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	defer ws.Close()

	readUntil := func(needle string) {
		t.Helper()
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		deadline := time.Now().Add(5 * time.Second)
		var acc []byte
		for time.Now().Before(deadline) {
			_, m, err := ws.ReadMessage()
			if err != nil {
				t.Fatalf("ws read waiting for %q: %v (acc=%q)", needle, err, acc)
			}
			acc = append(acc, m...)
			if strings.Contains(string(acc), needle) {
				return
			}
		}
		t.Fatalf("never saw %q (acc=%q)", needle, acc)
	}

	st1.in <- []byte("FIRST_STREAM_OK")
	readUntil("FIRST_STREAM_OK")

	_ = ws.WriteMessage(websocket.TextMessage, []byte("key-before"))
	select {
	case b := <-st1.sent:
		if string(b) != "key-before" {
			t.Fatalf("st1 got %q", b)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("keystroke did not reach first stream")
	}

	// Simulate guest reboot closing the serial stream: server must reacquire st2.
	// Close closed directly (not Finish) so finishN counts only server calls.
	st1.once.Do(func() { close(st1.closed) })
	readUntil("session resumed after VM reboot")

	for _, k := range []string{"k0", "k1", "k2", "k3", "k4"} {
		_ = ws.WriteMessage(websocket.TextMessage, []byte(k))
	}
	got := []string{}
	for i := 0; i < 5; i++ {
		select {
		case b := <-st2.sent:
			got = append(got, string(b))
		case <-time.After(3 * time.Second):
			t.Fatalf("only got %v on second stream", got)
		}
	}
	for i, k := range []string{"k0", "k1", "k2", "k3", "k4"} {
		if got[i] != k {
			t.Fatalf("second stream got %v, want ordered keys k0..k4", got)
		}
	}
	select {
	case b := <-st1.sent:
		t.Fatalf("stale first stream received input after reboot: %q", b)
	default:
	}

	ws.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && st2.freeN.Load() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if st1.freeN.Load() != 1 || st2.freeN.Load() != 1 {
		t.Fatalf("Free calls = st1:%d st2:%d, want 1 each", st1.freeN.Load(), st2.freeN.Load())
	}
	if st1.finishN.Load() != 1 || st2.finishN.Load() != 1 {
		t.Fatalf("Finish calls = st1:%d st2:%d, want exactly 1 each", st1.finishN.Load(), st2.finishN.Load())
	}
	be.mu.Lock()
	calls := be.calls
	be.mu.Unlock()
	if calls != 2 {
		t.Fatalf("OpenSerialConsole calls = %d, want 2", calls)
	}
}

package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
)

func TestWindowSize(t *testing.T) {
	for msg, want := range map[string]bool{
		`{"type":"resize","cols":94,"rows":24}`:   true,
		`{"type":"resize","cols":0,"rows":24}`:    false,
		`{"type":"resize","cols":9999,"rows":24}`: false,
		`{"cols":94,"rows":24}`:                   false,
		`{`:                                       false,
		`ls`:                                      false,
		``:                                        false,
	} {
		if _, _, ok := windowSize([]byte(msg)); ok != want {
			t.Errorf("windowSize(%q) = %v, want %v", msg, ok, want)
		}
	}
}

type resizeStream struct {
	*fakeStream
	sizes chan [2]int
}

func (s resizeStream) Resize(cols, rows int) error {
	s.sizes <- [2]int{cols, rows}
	return nil
}

// The size goes to a shell as a size; a serial port has none and must not get
// the message as if it was typed.
func TestSerialProxyWindowSize(t *testing.T) {
	const size = `{"type":"resize","cols":94,"rows":24}`
	open := func(t *testing.T, b *fakeConsoleBackend) *websocket.Conn {
		r := chi.NewRouter()
		r.Get("/api/vms/{id}/serial", (&Handler{compute: b}).SerialProxy)
		ts := httptest.NewServer(r)
		t.Cleanup(ts.Close)
		ws, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/api/vms/v1/serial", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		t.Cleanup(func() { ws.Close() })
		for _, m := range []string{size, "ls\n"} {
			if err := ws.WriteMessage(websocket.TextMessage, []byte(m)); err != nil {
				t.Fatal(err)
			}
		}
		return ws
	}
	mk := func() *fakeStream {
		return &fakeStream{in: make(chan []byte, 4), sent: make(chan []byte, 4), closed: make(chan struct{})}
	}

	shell := resizeStream{mk(), make(chan [2]int, 4)}
	open(t, &fakeConsoleBackend{stream: shell})
	select {
	case got := <-shell.sizes:
		if got != [2]int{94, 24} {
			t.Fatalf("size = %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the shell did not get its size")
	}

	port := mk()
	open(t, &fakeConsoleBackend{stream: port})
	select {
	case got := <-port.sent:
		if string(got) != "ls\n" {
			t.Fatalf("the serial port got %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no input")
	}
}

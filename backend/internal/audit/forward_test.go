package audit

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// collector reads octet-counted syslog messages and hands out their bodies.
func collector(t *testing.T, ln net.Listener) <-chan string {
	t.Helper()
	out := make(chan string, 2000)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				r := bufio.NewReader(conn)
				for {
					var n int
					if _, err := fmt.Fscanf(r, "%d ", &n); err != nil {
						return
					}
					msg := make([]byte, n)
					if _, err := io.ReadFull(r, msg); err != nil {
						return
					}
					out <- string(msg)
					if strings.Contains(string(msg), `"action":"hangup"`) {
						return
					}
				}
			}()
		}
	}()
	return out
}

func next(t *testing.T, ch <-chan string) (header string, e Entry) {
	t.Helper()
	select {
	case msg := <-ch:
		i := strings.IndexByte(msg, '{')
		if i < 0 {
			t.Fatalf("message without a body: %q", msg)
		}
		if err := json.Unmarshal([]byte(msg[i:]), &e); err != nil {
			t.Fatalf("%q: %v", msg, err)
		}
		return msg[:i], e
	case <-time.After(5 * time.Second):
		t.Fatal("nothing arrived")
		return "", e
	}
}

func startForward(t *testing.T, l *Logger, target func() string, cursor string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); l.Forward(ctx, target, cursor) }()
	return func() { cancel(); <-done }
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestForwardSurvivesAnOutageAndARestart(t *testing.T) {
	prev := forwardRetry
	forwardRetry = 20 * time.Millisecond
	t.Cleanup(func() { forwardRetry = prev })
	dir := t.TempDir()
	cursor := filepath.Join(dir, "forward.json")
	l, err := New(filepath.Join(dir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Log(Entry{Action: "old.one"})
	l.Log(Entry{Action: "settings.update"})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	got := collector(t, ln)
	var target atomic.Value
	target.Store("tcp://" + addr)
	stop := startForward(t, l, func() string { return target.Load().(string) }, cursor)

	// Turning it on does not send the history, only the change itself.
	header, e := next(t, got)
	if e.Action != "settings.update" || !strings.HasPrefix(header, "<109>1 20") || !strings.HasSuffix(header, " webkvm - settings.update - ") {
		t.Fatalf("first message: %q %+v", header, e)
	}
	l.Log(Entry{Action: "auth.login_failed", User: "ana", Hash: "x"})
	if header, e = next(t, got); e.User != "ana" || e.Seq != 3 || !strings.HasPrefix(header, "<108>1 ") {
		t.Fatalf("second message: %q %+v", header, e)
	}

	// The collector drops the connection and goes away; more entries than
	// memory holds pile up, across a restart of the forwarder.
	l.Log(Entry{Action: "hangup"})
	next(t, got)
	_ = ln.Close()
	for range recentEntries + 50 {
		l.Log(Entry{Action: "during.outage"})
	}
	waitFor(t, "the outage to show", func() bool { st := l.ForwardStatus(); return st.Error != "" && st.Pending >= recentEntries })
	stop()
	if ln, err = net.Listen("tcp", addr); err != nil {
		t.Skipf("the port was taken: %v", err)
	}
	defer ln.Close()
	got = collector(t, ln)
	stop = startForward(t, l, func() string { return target.Load().(string) }, cursor)
	defer func() { stop() }()
	want := int64(5)
	for want <= 4+recentEntries+50 {
		_, e := next(t, got)
		if e.Seq > want {
			t.Fatalf("entry %d lost, got %d", want, e.Seq)
		}
		if e.Seq == want {
			want++
		}
	}
	waitFor(t, "an empty queue", func() bool { st := l.ForwardStatus(); return st.Pending == 0 && st.Error == "" })

	target.Store("")
	if _, e := next(t, got); e.Action != "audit.forward.disabled" {
		t.Fatalf("last message %q", e.Action)
	}
	waitFor(t, "it to turn off", func() bool { return !l.ForwardStatus().Enabled })
	l.Log(Entry{Action: "not.sent"})
	select {
	case msg := <-got:
		t.Fatalf("sent while off: %s", msg)
	case <-time.After(60 * time.Millisecond):
	}
}

func TestForwardUDPTrimsLargeEntries(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	dir := t.TempDir()
	l, err := New(filepath.Join(dir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Log(Entry{Action: "vm.update", Resource: "web", Detail: map[string]any{"x": strings.Repeat("a", 2*forwardUDPMax)}})
	stop := startForward(t, l, func() string { return "udp://" + pc.LocalAddr().String() }, filepath.Join(dir, "f.json"))
	defer stop()
	buf := make([]byte, 64<<10)
	_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	if n > forwardUDPMax || !strings.Contains(string(buf[:n]), `"truncated":true`) || !strings.Contains(string(buf[:n]), `"resource":"web"`) {
		t.Fatalf("%d bytes: %.300s", n, buf[:n])
	}
}

func TestSyslogHeaderCannotBeForged(t *testing.T) {
	msg := string(syslogMessage("mi host\n<1>", Entry{Time: "2026-01-01T00:00:00Z", Action: "a b\nñ", User: "x\n<13>1 fake"}, 0))
	if strings.ContainsAny(msg, "\n") || !strings.HasPrefix(msg, "<109>1 2026-01-01T00:00:00Z mihost<1> webkvm - ab - {") {
		t.Fatalf("message = %q", msg)
	}
}

func TestParseForwardURL(t *testing.T) {
	for raw, want := range map[string]string{
		"udp://siem": "udp siem:514", "tcp://10.0.0.1:1514": "tcp 10.0.0.1:1514", "tls://[fd00::1]/": "tls [fd00::1]:6514",
	} {
		network, addr, err := ParseForwardURL(raw)
		if err != nil || network+" "+addr != want {
			t.Errorf("%s = %s %s, %v", raw, network, addr, err)
		}
	}
	for _, bad := range []string{"", "siem:514", "http://siem", "tcp://", "tcp://siem:99999", "tcp://u:p@siem", "tcp://siem/x", "tcp://siem?x=1"} {
		if _, _, err := ParseForwardURL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A peer that stops reading leaves the data unconfirmed: it is not delivered.
func TestForwardWaitsForTheAcknowledgement(t *testing.T) {
	old := forwardAckWait
	forwardAckWait = 200 * time.Millisecond
	defer func() { forwardAckWait = old }()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := dialSyslog(context.Background(), "tcp://"+ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.send("h", []Entry{{Seq: 1, Action: "a"}}); err != nil {
		t.Fatalf("a small entry is confirmed by the kernel of the peer: %v", err)
	}
	// Fill the peer's window until some of it stays on this side.
	_ = c.SetWriteDeadline(time.Now().Add(300 * time.Millisecond))
	for buf := make([]byte, 1<<20); ; {
		if _, err := c.Write(buf); err != nil {
			break
		}
	}
	if err := c.acknowledged(); err == nil {
		t.Fatal("unconfirmed data was taken as delivered")
	}
}

func TestOversizedSyslogResource(t *testing.T) {
	msg := syslogMessage("host", Entry{Action: "image.pull", Resource: strings.Repeat("<", 100000), Seq: 42}, forwardUDPMax)
	if len(msg) > forwardUDPMax || !strings.Contains(string(msg), `"seq":42`) || !strings.Contains(string(msg), `"truncated":true`) {
		t.Fatalf("invalid truncated message (%d bytes)", len(msg))
	}
}

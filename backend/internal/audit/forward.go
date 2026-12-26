package audit

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Forwarding sends every audit entry to a syslog collector (RFC 5424), so the
// trail survives the loss or the takeover of this host. The log on disk is
// the queue: the forwarder keeps the number of the last entry it delivered
// and resumes from there after an outage or a restart. Over TCP and TLS an
// entry can arrive twice; over UDP it can get lost on the way.

const (
	recentEntries = 256
	forwardBatch  = 500
	// forwardUDPMax keeps a datagram within what collectors accept.
	forwardUDPMax = 8 << 10
	// 13 is the "log audit" facility.
	syslogFacility = 13
)

var (
	forwardRetry   = 30 * time.Second
	forwardAckWait = 10 * time.Second
)

// ForwardStatus tells how the forwarding is going.
type ForwardStatus struct {
	Enabled  bool   `json:"enabled"`
	Sent     int64  `json:"sent"`
	Pending  int64  `json:"pending"`
	LastSent string `json:"last_sent,omitempty"`
	Error    string `json:"error,omitempty"`
}

type forwarder struct {
	mu     sync.Mutex
	status ForwardStatus
	cursor int64
}

// ParseForwardURL checks a collector address: udp://, tcp:// or tls://, with
// the usual port when none is given.
func ParseForwardURL(raw string) (network, addr string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", "", errors.New("must look like udp://host:514, tcp://host:514 or tls://host:6514")
	}
	port := u.Port()
	switch u.Scheme {
	case "udp", "tcp":
		if port == "" {
			port = "514"
		}
	case "tls":
		if port == "" {
			port = "6514"
		}
	default:
		return "", "", errors.New("must start with udp://, tcp:// or tls://")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", "", errors.New("invalid port")
	}
	return u.Scheme, net.JoinHostPort(u.Hostname(), port), nil
}

// ForwardStatus returns the state of the forwarding.
func (l *Logger) ForwardStatus() ForwardStatus {
	if l == nil {
		return ForwardStatus{}
	}
	last := l.last()
	l.fwd.mu.Lock()
	defer l.fwd.mu.Unlock()
	st := l.fwd.status
	if st.Enabled {
		st.Pending = max(last-l.fwd.cursor, 0)
	}
	return st
}

func (l *Logger) last() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastSeq
}

// remember keeps the entry for the forwarder and wakes it up.
func (l *Logger) rememberLocked(e Entry) {
	if len(l.recent) == recentEntries {
		l.recent = append(l.recent[:0], l.recent[1:]...)
	}
	l.recent = append(l.recent, e)
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// since returns the entries after seq in order, from memory when they are
// there and from the files otherwise.
func (l *Logger) since(seq int64) ([]Entry, error) {
	l.mu.Lock()
	if seq >= l.lastSeq {
		l.mu.Unlock()
		return nil, nil
	}
	if len(l.recent) > 0 && l.recent[0].Seq <= seq+1 {
		entries := after(l.recent, seq)
		l.mu.Unlock()
		return entries, nil
	}
	// Keep the files open across rotation, but release the writer lock before
	// parsing a backlog. Limit the live file to its last complete entry.
	var files []*os.File
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	for i := maxBackups; i >= 0; i-- {
		p := l.path
		if i > 0 {
			p += "." + strconv.Itoa(i)
		}
		f, err := os.Open(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			l.mu.Unlock()
			return nil, err
		}
		files = append(files, f)
	}
	var size int64
	if len(files) > 0 {
		info, err := files[len(files)-1].Stat()
		if err != nil {
			l.mu.Unlock()
			return nil, err
		}
		size = info.Size()
	}
	l.mu.Unlock()
	var all []Entry
	for i, f := range files {
		var reader io.Reader = f
		if i == len(files)-1 {
			reader = io.LimitReader(f, size)
		}
		es, err := decodeEntries(reader, f.Name())
		if err != nil {
			return nil, err
		}
		all = append(all, after(es, seq)...)
		if len(all) >= forwardBatch {
			return all[:forwardBatch], nil
		}
	}
	return all, nil
}

func after(entries []Entry, seq int64) []Entry {
	var out []Entry
	for _, e := range entries {
		if e.Seq > seq && len(out) < forwardBatch {
			out = append(out, e)
		}
	}
	return out
}

// Forward runs until ctx ends. target returns the collector ("" for none) and
// is asked again before every batch, so a change of settings needs no restart.
func (l *Logger) Forward(ctx context.Context, target func() string, cursorFile string) {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "-"
	}
	var conn *syslogConn
	drop := func() {
		if conn != nil {
			_ = conn.Close()
			conn = nil
		}
	}
	defer drop()
	l.fwd.load(cursorFile)
	tick := time.NewTicker(forwardRetry)
	defer tick.Stop()
	for {
		dest := strings.TrimSpace(target())
		if conn != nil && conn.dest != dest {
			// Notify the former collector without sending later audit data
			// or revealing the new address. Never reconnect after removal.
			action := "audit.forward.changed"
			if dest == "" {
				action = "audit.forward.disabled"
			}
			_ = conn.send(host, []Entry{{Time: time.Now().UTC().Format(time.RFC3339), Action: action}})
			drop()
		}
		more := false
		if dest == "" {
			l.fwd.disable(cursorFile)
		} else {
			l.fwd.enable(l.last(), cursorFile)
			var err error
			more, err = l.forwardBatch(ctx, &conn, dest, host, cursorFile)
			if err != nil {
				drop()
			}
			l.fwd.result(err)
		}
		if more && ctx.Err() == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-l.wake:
		case <-tick.C:
		}
	}
}

func (l *Logger) forwardBatch(ctx context.Context, conn **syslogConn, dest, host, cursorFile string) (more bool, err error) {
	l.fwd.mu.Lock()
	cursor := l.fwd.cursor
	l.fwd.mu.Unlock()
	if cursor >= l.last() {
		return false, nil
	}
	if *conn == nil || (*conn).closedByPeer() {
		if *conn != nil {
			_ = (*conn).Close()
		}
		if *conn, err = dialSyslog(ctx, dest); err != nil {
			*conn = nil
			return false, err
		}
	}
	entries, err := l.since(cursor)
	if err != nil || len(entries) == 0 {
		return false, err
	}
	if err := (*conn).send(host, entries); err != nil {
		return false, err
	}
	l.fwd.advance(entries[len(entries)-1].Seq, int64(len(entries)), cursorFile)
	return true, nil
}

func (f *forwarder) load(file string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cursor = -1
	var saved struct {
		Seq int64 `json:"seq"`
	}
	if b, err := os.ReadFile(file); err == nil && json.Unmarshal(b, &saved) == nil {
		f.cursor = saved.Seq
	}
}

// enable starts at the next entry the first time: turning the forwarding on
// does not send the history. It does the same if the log was started anew.
func (f *forwarder) enable(last int64, file string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status.Enabled = true
	if f.cursor < 0 || f.cursor > last {
		f.cursor = max(last-1, 0) // the change that turned it on is the first to go
		f.save(file)
	}
}

func (f *forwarder) disable(file string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cursor >= 0 {
		_ = os.Remove(file)
	}
	f.cursor = -1
	f.status = ForwardStatus{}
}

func (f *forwarder) advance(seq, n int64, file string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cursor = seq
	f.status.Sent += n
	f.status.LastSent = time.Now().UTC().Format(time.RFC3339)
	f.save(file)
}

func (f *forwarder) save(file string) {
	tmp := file + ".tmp"
	if os.WriteFile(tmp, fmt.Appendf(nil, "{\"seq\":%d}\n", f.cursor), 0o600) == nil {
		_ = os.Rename(tmp, file)
	}
}

func (f *forwarder) result(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status.Error = ""
	if err != nil {
		f.status.Error = err.Error()
	}
}

type syslogConn struct {
	net.Conn
	dest string
	udp  bool
}

func dialSyslog(ctx context.Context, dest string) (*syslogConn, error) {
	network, addr, err := ParseForwardURL(dest)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var conn net.Conn
	if network == "tls" {
		conn, err = (&tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12}}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	if err != nil {
		return nil, err
	}
	return &syslogConn{Conn: conn, dest: dest, udp: network == "udp"}, nil
}

// closedByPeer spots a collector that went away while nothing was being sent:
// the first write after that would be accepted and lost.
func (c *syslogConn) closedByPeer() bool {
	if c.udp {
		return false
	}
	_ = c.SetReadDeadline(time.Now().Add(time.Millisecond))
	defer func() { _ = c.SetReadDeadline(time.Time{}) }()
	_, err := c.Read(make([]byte, 1))
	var timeout net.Error
	return err != nil && (!errors.As(err, &timeout) || !timeout.Timeout())
}

func (c *syslogConn) send(host string, entries []Entry) error {
	if err := c.SetWriteDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return err
	}
	if c.udp {
		for _, e := range entries {
			if _, err := c.Write(syslogMessage(host, e, forwardUDPMax)); err != nil {
				return err
			}
		}
		return nil
	}
	// Octet counting (RFC 6587 and 5425): the length goes before the message.
	w := bufio.NewWriter(c)
	for _, e := range entries {
		msg := syslogMessage(host, e, 0)
		_, _ = fmt.Fprintf(w, "%d ", len(msg))
		_, _ = w.Write(msg)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	return c.acknowledged()
}

// acknowledged waits until the collector's machine has confirmed all that was
// written. A write only reaches the kernel: with the network cut it succeeds,
// and the entries would be gone if the collector restarted meanwhile.
func (c *syslogConn) acknowledged() error {
	conn := c.Conn
	if t, ok := conn.(*tls.Conn); ok {
		conn = t.NetConn()
	}
	sc, ok := conn.(syscall.Conn)
	if !ok {
		return nil
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return err
	}
	for deadline := time.Now().Add(forwardAckWait); ; time.Sleep(10 * time.Millisecond) {
		var unacked int
		var ioErr error
		if err := raw.Control(func(fd uintptr) { unacked, ioErr = unix.IoctlGetInt(int(fd), unix.SIOCOUTQ) }); err != nil {
			return err
		}
		if ioErr != nil || unacked == 0 {
			return nil // a kernel that cannot tell: as good as before
		}
		if time.Now().After(deadline) {
			return errors.New("the collector does not acknowledge what it is sent")
		}
	}
}

func syslogMessage(host string, e Entry, limit int) []byte {
	severity := 5 // notice
	if e.Error != "" || strings.Contains(e.Action, "fail") || strings.Contains(e.Action, "blocked") {
		severity = 4 // warning
	}
	header := fmt.Sprintf("<%d>1 %s %s webkvm - %s - ", syslogFacility*8+severity, syslogToken(e.Time, 64), syslogToken(host, 255), syslogToken(e.Action, 32))
	body, err := json.Marshal(e)
	if err == nil && limit > 0 && len(header)+len(body) > limit {
		e.Detail = map[string]any{"truncated": true}
		e.Error = e.Error[:min(len(e.Error), 512)]
		body, err = json.Marshal(e)
		if len(header)+len(body) > limit {
			// Escaping can expand any field. Keep a reference to the full local entry.
			body, err = json.Marshal(Entry{Time: syslogToken(e.Time, 64), Action: syslogToken(e.Action, 32), Seq: e.Seq, Detail: e.Detail})
		}
	}
	if err != nil {
		body = []byte("{}")
	}
	return append([]byte(header), body...)
}

// syslogToken fits a value in a header field: printable ASCII without spaces.
func syslogToken(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if r <= ' ' || r > '~' {
			return -1
		}
		return r
	}, s)
	if s == "" {
		return "-"
	}
	return s[:min(len(s), limit)]
}

package libvirt

import (
	"context"
	"testing"
	"time"
)

// testConnURI is libvirt's built-in fake driver — a real (in-process)
// connection with no hypervisor required, so these tests exercise the
// actual libvirt connection lifecycle instead of mocking it away.
const testConnURI = "test:///default"

func TestOpen_ConnectsSuccessfully(t *testing.T) {
	c := NewConnector(testConnURI, nil)
	if err := c.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	if !c.IsConnected() {
		t.Error("IsConnected() = false after a successful Open()")
	}
}

func TestOpen_IsIdempotent(t *testing.T) {
	c := NewConnector(testConnURI, nil)
	if err := c.Open(); err != nil {
		t.Fatalf("first Open: %v", err)
	}
	defer c.Close()

	// Calling Open() again (e.g. a reconnect attempt) must not leak or
	// panic on the previous handle — it should just replace it.
	if err := c.Open(); err != nil {
		t.Fatalf("second Open: %v", err)
	}
	if !c.IsConnected() {
		t.Error("IsConnected() = false after re-Open()")
	}
}

func TestEnsureConnected_RecoversFromADeadConnection(t *testing.T) {
	c := NewConnector(testConnURI, nil)
	if err := c.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	if !c.IsConnected() {
		t.Fatal("precondition failed: not connected after Open()")
	}

	// Simulate a mid-runtime drop (libvirtd restart, network blip, ...)
	// by killing the underlying handle directly, the same way a dead
	// socket would surface: IsAlive() starts failing.
	c.mu.Lock()
	c.conn.Close()
	c.mu.Unlock()

	if c.IsConnected() {
		t.Fatal("precondition failed: still reports connected after killing the handle")
	}

	// Before the fix, ensureConnected only ever checked liveness and
	// never reopened — this would have returned an error forever.
	if err := c.ensureConnected(); err != nil {
		t.Fatalf("ensureConnected did not recover: %v", err)
	}
	if !c.IsConnected() {
		t.Error("IsConnected() = false after ensureConnected() recovered")
	}
}

func TestEnsureConnected_NoOpWhenAlreadyAlive(t *testing.T) {
	c := NewConnector(testConnURI, nil)
	if err := c.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	before := c.Get()
	if err := c.ensureConnected(); err != nil {
		t.Fatalf("ensureConnected: %v", err)
	}
	after := c.Get()
	if before != after {
		t.Error("ensureConnected reopened a connection that was already alive")
	}
}

func TestEnsureConnected_FailsCleanlyWithNoURIAndNoConnection(t *testing.T) {
	c := NewConnector("test:///nonexistent-driver-path", nil)
	if err := c.ensureConnected(); err == nil {
		t.Error("expected an error reconnecting to a bogus URI, got nil")
	}
}

func TestIsConnected_FalseBeforeOpen(t *testing.T) {
	c := NewConnector(testConnURI, nil)
	if c.IsConnected() {
		t.Error("IsConnected() = true before Open() was ever called")
	}
}

func TestWaitForPools_ZeroTimeoutReturnsImmediately(t *testing.T) {
	c := NewConnector(testConnURI, nil)
	ctx := context.Background()
	if err := c.WaitForPools(ctx, 0); err != nil {
		t.Errorf("WaitForPools with 0 timeout returned error: %v", err)
	}
}

func TestWaitForPools_SuccessWithTestDriver(t *testing.T) {
	c := NewConnector(testConnURI, nil)
	if err := c.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := c.WaitForPools(ctx, 1*time.Second); err != nil {
		t.Errorf("WaitForPools returned error: %v", err)
	}
}

// A running pool whose directory still exists belongs to the instance
// serving it; redefining it from another DATA_DIR would move that storage.
func TestPoolPathConflict(t *testing.T) {
	for _, tc := range []struct {
		running, exists, want bool
	}{
		{true, true, true},
		{true, false, false},
		{false, true, false},
		{false, false, false},
	} {
		if got := poolPathConflict(tc.running, tc.exists); got != tc.want {
			t.Errorf("running=%v exists=%v: got %v, want %v", tc.running, tc.exists, got, tc.want)
		}
	}
}

func TestClose_IsSafeToCallTwice(t *testing.T) {
	c := NewConnector(testConnURI, nil)
	if err := c.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	c.Close()
	c.Close() // must not panic
	if c.IsConnected() {
		t.Error("IsConnected() = true after Close()")
	}
}

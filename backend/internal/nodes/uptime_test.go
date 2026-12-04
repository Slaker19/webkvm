package nodes

import "testing"

// A node still on an older build reports only the process uptime; the host
// uptime must win whenever it is present.
func TestHostUptimeOrProcess(t *testing.T) {
	if got := hostUptimeOrProcess(3600, 120); got != 3600 {
		t.Fatalf("host uptime = %d, want 3600", got)
	}
	if got := hostUptimeOrProcess(0, 120); got != 120 {
		t.Fatalf("fallback = %d, want 120", got)
	}
}

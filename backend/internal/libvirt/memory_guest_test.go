package libvirt

import (
	"testing"
	"time"
)

// QEMU keeps the figures of the boot until it is told to ask the guest.
func TestGuestMemoryOnlyTrustsFiguresThatChange(t *testing.T) {
	s := newVMMetricsState("vm", 10)
	now := time.Now()
	for i, step := range []struct {
		after      time.Duration
		updated    uint64
		ask, stale bool
	}{
		{0, 100, true, true},                 // a figure of unknown age
		{5 * time.Second, 100, false, true},  // already asked
		{5 * time.Second, 110, false, false}, // the guest answers
		{20 * time.Second, 110, false, false},
		{40 * time.Second, 110, true, true}, // a new process, or the driver is gone
		{10 * time.Second, 170, false, false},
	} {
		now = now.Add(step.after)
		if ask, stale := s.guestMemory(step.updated, now); ask != step.ask || stale != step.stale {
			t.Errorf("step %d: ask %v, stale %v", i, ask, stale)
		}
	}
}

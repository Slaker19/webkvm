package ha

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Council P1(b): a NEW placement onto a node without an approved pcsd
// identity is refused before pcs runs; a workload already on that node is
// not refused (recovery must never be blocked by identity).
func TestMoveRefusedOntoUnapprovedNodeBeforePCS(t *testing.T) {
	key := WorkloadKey{Kind: KindKVM, Name: "web_1"}
	f := &fakePCS{cib: labCIB, status: labStatus}
	_, err := MoveWorkload(context.Background(), f, key, "ha2", MoveOptions{
		IdentityBlocked: map[string]bool{"ha2": true},
	})
	var oe *OpError
	if !errors.As(err, &oe) || oe.Code != CodePCSPinMissing {
		t.Fatalf("err = %v, want %s", err, CodePCSPinMissing)
	}
	if f.has("resource move") {
		t.Fatalf("pcs move must not run: %v", f.cmds)
	}
}

func TestMoveAllowedWhenIdentityApprovedOrNotChecked(t *testing.T) {
	key := WorkloadKey{Kind: KindKVM, Name: "web_1"}
	f := &fakePCS{cib: labCIB, statuses: []string{labStatus, labStatus}}
	_, _ = MoveWorkload(context.Background(), f, key, "ha2", MoveOptions{
		Timeout: 5 * time.Millisecond, PollInterval: time.Millisecond,
		IdentityBlocked: map[string]bool{"ha1": true},
	})
	if !f.has("resource move") {
		t.Fatalf("approved target must reach pcs: %v", f.cmds)
	}
}

func TestRecoveryOnAlreadyPlacedNodeIsNotBlocked(t *testing.T) {
	key := WorkloadKey{Kind: KindKVM, Name: "web_1"}
	f := &fakePCS{cib: labCIB, status: labStatus}
	w, err := MoveWorkload(context.Background(), f, key, "ha1", MoveOptions{
		IdentityBlocked: map[string]bool{"ha1": true},
	})
	if err != nil || w.Node != "ha1" {
		t.Fatalf("already-placed workload must be a no-op, not refused: %+v %v", w, err)
	}
}

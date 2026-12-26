package compute

import (
	"errors"
	"fmt"
	"testing"

	"webkvm/internal/libvirt"
)

// The handlers only know the errors of this package.
func TestKVMDiskConflictsAreTranslated(t *testing.T) {
	for from, want := range map[error]error{
		libvirt.ErrDisksBusy:          ErrDisksBusy,
		libvirt.ErrHasLinkedClones:    ErrHasLinkedClones,
		libvirt.ErrSourceAutostarts:   ErrSourceAutostarts,
		libvirt.ErrHasSnapshotsToMove: ErrHasSnapshotsToMove,
	} {
		if got := kvmErr(fmt.Errorf("start web: %w", from)); !errors.Is(got, want) {
			t.Errorf("%v became %v", from, got)
		}
	}
	// The interface builds its message from what follows the last colon.
	got := kvmErr(fmt.Errorf("%w: web-01.qcow2", libvirt.ErrHasLinkedClones))
	if want := ErrHasLinkedClones.Error() + ": web-01.qcow2"; got.Error() != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if kvmErr(nil) != nil {
		t.Error("no error became one")
	}
}

package libvirt

import (
	"errors"
	"testing"
)

func TestChangeMediaErr(t *testing.T) {
	locked := errors.New("virError(Code=9, Domain=10, Message='operation failed: timed out waiting to open tray of 'sda'')")
	if err := changeMediaErr(locked); !errors.Is(err, ErrCDROMLocked) {
		t.Errorf("locked tray: %v", err)
	}
	other := errors.New("no space")
	if err := changeMediaErr(other); err != other {
		t.Errorf("other error changed: %v", err)
	}
	if changeMediaErr(nil) != nil {
		t.Error("success turned into an error")
	}
}

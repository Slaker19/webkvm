package libvirt

import (
	"context"
	"errors"
	"testing"

	"webkvm/internal/sysutil"
)

func TestCheckBridgePort(t *testing.T) {
	for _, blocked := range []string{"-o", "-4", "-6", "error", ""} {
		runner := &sysutil.MockCommandRunner{Handler: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if blocked == "error" {
				return nil, errors.New("cannot inspect routes")
			}
			if args[0] == blocked {
				return []byte("in use"), nil
			}
			return nil, nil
		}}
		if err := checkBridgePort("eth0", runner); (err != nil) != (blocked != "") {
			t.Errorf("blocked %q: %v", blocked, err)
		}
	}
}

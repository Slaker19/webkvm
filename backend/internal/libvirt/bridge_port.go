package libvirt

import (
	"fmt"
	"strings"
	"time"

	"webkvm/internal/sysutil"
)

// Adding a port does not transfer host addresses or routes to the bridge.
// Inspect every candidate before changing any port or persisting autostart.
func checkBridgePort(card string, runner sysutil.CommandRunner) error {
	for _, args := range [][]string{
		{"-o", "addr", "show", "dev", card, "scope", "global"},
		{"-4", "route", "show", "table", "all", "default", "dev", card},
		{"-6", "route", "show", "table", "all", "default", "dev", card},
	} {
		out, err := runner.RunWithTimeout("ip", 3*time.Second, args...)
		if err != nil {
			return fmt.Errorf("inspect interface %s: %w", card, err)
		}
		if strings.TrimSpace(string(out)) != "" {
			return badNetwork("interface %q has a host address or default route; migrate the host network before attaching it", card)
		}
	}
	return nil
}

// A router may ignore ICMP while still answering ARP.
func gatewayAnswers(card, gateway string, runner sysutil.CommandRunner) bool {
	if _, err := runner.RunWithTimeout("ping", 4*time.Second, "-c", "2", "-W", "1", "-I", card, gateway); err == nil {
		return true
	}
	out, err := runner.RunWithTimeout("ip", 3*time.Second, "neigh", "show", gateway, "dev", card)
	return err == nil && strings.Contains(string(out), "lladdr") && !strings.Contains(string(out), "FAILED")
}

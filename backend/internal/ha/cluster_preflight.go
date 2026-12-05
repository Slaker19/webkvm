package ha

import (
	"context"
	"net/netip"
	"strings"
)

// CodeSelfResolution: the local hostname must resolve to a routable address.
// Debian maps it to 127.0.1.1 and pcs cluster formation then fails with
// "Unable to communicate" or timeouts.
const CodeSelfResolution = "self_resolution"

// selfResolutionCheck returns whether the own hostname resolves to at least one
// routable (non-loopback, non-link-local) address, and a detail line.
func selfResolutionCheck(ctx context.Context, env ClusterEnv) (bool, string) {
	name, err := env.Hostname()
	if err != nil || name == "" {
		return false, "the local hostname is unknown"
	}
	addrs, err := env.LookupHost(ctx, name)
	if err != nil {
		return false, name + " does not resolve: " + err.Error()
	}
	var loop []string
	for _, a := range addrs {
		ip, err := netip.ParseAddr(a)
		if err != nil {
			continue
		}
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			if len(loop) == 0 || !containsStr(loop, a) {
				loop = append(loop, a)
			}
			continue
		}
		return true, name + " resolves to " + a
	}
	if len(loop) == 0 {
		return false, name + " has no usable address"
	}
	return false, name + " resolves only to " + strings.Join(loop, ", ") +
		" (map the real address in /etc/hosts; cloud-init may rewrite it, see the HA runbook)"
}

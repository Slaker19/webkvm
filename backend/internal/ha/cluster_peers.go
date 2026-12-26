package ha

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// CodePeerPCSDPort: every planned node must accept TCP on the pcsd port.
// pcs cluster formation and the HA join both talk to pcsd on 2224.
const CodePeerPCSDPort = "peer_pcsd_port"

// CodePCSVersion: the installed pcs must be one WebKVM has validated.
const CodePCSVersion = "pcs_version"

// validatedPCSVersions are the pcs releases with evidence in the repository:
// 0.12.0.2 (Debian 13 lab, formed two-node cluster) and 0.12.1 (reference
// sources). Any other version is a warning, not a blocker.
var validatedPCSVersions = []string{"0.12.0.2", "0.12.1"}

// peerPCSDPorts dials pcsd (TCP 2224) on every node and reports the ones that
// do not answer. Corosync runs on UDP 5405, which a TCP probe cannot verify;
// that is reported as a limit, not a pass.
func peerPCSDPorts(ctx context.Context, env ClusterEnv, nodes []ClusterNode) (bool, string) {
	var bad []string
	for _, n := range nodes {
		addr := strings.TrimSpace(n.Address)
		if addr == "" {
			bad = append(bad, n.Name+" (no address)")
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := env.DialCheck(cctx, "tcp", net.JoinHostPort(addr, pcsdDialPort))
		if err != nil {
			// One retry: a single dropped SYN must not block a plan.
			time.Sleep(time.Second)
			err = env.DialCheck(cctx, "tcp", net.JoinHostPort(addr, pcsdDialPort))
		}
		cancel()
		if err != nil {
			bad = append(bad, fmt.Sprintf("%s (%s:%s)", n.Name, addr, pcsdDialPort))
		}
	}
	if len(bad) > 0 {
		return false, "pcsd does not answer on TCP " + pcsdDialPort + " for: " + strings.Join(bad, ", ")
	}
	return true, fmt.Sprintf("pcsd answers on TCP %s on all %d nodes (corosync UDP 5405 is not verifiable from here)", pcsdDialPort, len(nodes))
}

// dynamicAddresses returns the nodes whose address comes from DHCP. corosync.conf
// names the nodes by address: if the router gives one of them another, that node
// is out of the cluster. A node that cannot be asked is not in the list.
func dynamicAddresses(ctx context.Context, env ClusterEnv, nodes []ClusterNode) []string {
	var local []netip.Addr
	if env.LocalIPs != nil {
		local = env.LocalIPs()
	}
	found := make([]string, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		addr, err := netip.ParseAddr(strings.TrimSpace(n.Address))
		if err != nil {
			continue
		}
		wg.Go(func() {
			var out string
			if slices.Contains(local, addr) {
				b, _ := env.run(ctx, 5*time.Second, "ip", "-o", "addr", "show")
				out = string(b)
			} else if env.RemoteRun != nil {
				cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				out, _ = env.RemoteRun(cctx, n.Name, "ip -o addr show")
			}
			if isDynamic(out, addr) {
				found[i] = fmt.Sprintf("%s (%s)", n.Name, addr)
			}
		})
	}
	wg.Wait()
	return slices.DeleteFunc(found, func(s string) bool { return s == "" })
}

// isDynamic reports whether `ip -o addr show` has an address with an expiry date.
func isDynamic(out string, addr netip.Addr) bool {
	for line := range strings.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) > 3 && strings.HasPrefix(fields[3], addr.String()+"/") {
			return slices.Contains(fields, "dynamic")
		}
	}
	return false
}

// validatedPCSVersion reports whether the installed pcs has repository evidence.
// Debian revisions (0.12.0.2-1) are ignored.
func validatedPCSVersion(v string) bool {
	up := upstreamVersion(v)
	for _, ok := range validatedPCSVersions {
		if up == ok {
			return true
		}
	}
	return false
}

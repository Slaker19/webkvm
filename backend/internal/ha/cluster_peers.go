package ha

import (
	"context"
	"fmt"
	"net"
	"strings"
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

// pcsVersion returns the first token printed by `pcs --version`.
func (e ClusterEnv) pcsVersion(ctx context.Context) (string, error) {
	out, err := e.run(ctx, 5*time.Second, "pcs", "--version")
	if err != nil {
		return "", err
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) == 0 {
		return "", fmt.Errorf("empty pcs --version output")
	}
	return fields[0], nil
}

// validatedPCSVersion reports whether the installed pcs has repository evidence.
func validatedPCSVersion(v string) bool {
	for _, ok := range validatedPCSVersions {
		if v == ok {
			return true
		}
	}
	return false
}

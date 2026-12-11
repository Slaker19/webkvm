package api

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"webkvm/internal/vzdump"
)

// parseNetPlan reads the import dialog's network choice. "keep" is the safe
// default: the copy keeps the address it had on Proxmox.
func parseNetPlan(mode, ip, gw string) (vzdump.NetPlan, error) {
	plan := vzdump.NetPlan{Mode: vzdump.NetMode(strings.TrimSpace(mode))}
	switch plan.Mode {
	case "", vzdump.NetKeep:
		plan.Mode = vzdump.NetKeep
		return plan, nil
	case vzdump.NetDHCP:
		return plan, nil
	case vzdump.NetStatic:
		addr := strings.TrimSpace(ip)
		if _, _, err := net.ParseCIDR(addr); err != nil {
			return plan, fmt.Errorf("invalid static address %q (use CIDR, e.g. 192.168.1.50/24)", addr)
		}
		plan.Address = addr
		if g := strings.TrimSpace(gw); g != "" {
			if net.ParseIP(g) == nil {
				return plan, fmt.Errorf("invalid gateway %q", g)
			}
			plan.Gateway = g
		}
		return plan, nil
	default:
		return plan, fmt.Errorf("net_mode must be keep, dhcp or static")
	}
}

// netPlanWarnings turns a NetReport into operator-facing warnings: a static
// address that already answers on the LAN is usually the still-running source
// container, and starting the copy with it would break the network.
func netPlanWarnings(plan vzdump.NetPlan, report vzdump.NetReport) []string {
	var out []string
	if plan.Mode != vzdump.NetKeep && report.Unsupported != "" {
		out = append(out, "no se pudo cambiar la red: "+report.Unsupported)
	}
	var addrs []string
	switch plan.Mode {
	case vzdump.NetStatic:
		addrs = []string{plan.Address}
	case vzdump.NetDHCP:
		return out
	default:
		addrs = report.Addresses
	}
	seen := map[string]bool{}
	for _, cidr := range addrs {
		ip := cidr
		if parsed, _, err := net.ParseCIDR(cidr); err == nil {
			ip = parsed.String()
		}
		if ip == "" || seen[ip] {
			continue
		}
		seen[ip] = true
		if ipInUse(ip) {
			out = append(out, fmt.Sprintf("la IP %s ya responde en la red; si es el contenedor de origen, apágalo antes de arrancar esta copia", ip))
		}
	}
	return out
}

// arpEntryExists reads /proc/net/arp: flags & 0x2 means a complete entry.
func arpEntryExists(ip string) bool {
	raw, err := os.ReadFile("/proc/net/arp")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 4 || f[0] != ip {
			continue
		}
		if f[2] == "0x2" && f[3] != "00:00:00:00:00:00" {
			return true
		}
	}
	return false
}

// ipInUse answers "does something reply at this address right now?". ICMP is
// the best signal; when ping is not installed, a few common TCP ports are
// tried, which catches DNS and web workloads such as the AdGuard case.
func ipInUse(ip string) bool {
	// The L2 neighbour table is the most reliable signal on a LAN where the
	// host firewalls ICMP and DNS: if the address has a resolved MAC, some
	// machine is still using it.
	if arpEntryExists(ip) {
		return true
	}
	if path, err := exec.LookPath("ping"); err == nil {
		cmd := exec.Command(path, "-c", "1", "-W", "1", ip)
		if cmd.Run() == nil {
			return true
		}
		// ICMP may be blocked by the service sandbox or the network; the TCP
		// probe below is still a valid "something answers here" signal.
	}
	for _, port := range []string{"22", "53", "80", "443"} {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(ip, port), 400*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return true
		}
	}
	return false
}

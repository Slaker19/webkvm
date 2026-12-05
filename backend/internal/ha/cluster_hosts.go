package ha

import (
	"net/netip"
	"strings"
)

// CloudInitHostsDropInName is the cloud-init drop-in WebKVM writes on HA nodes.
const CloudInitHostsDropInName = "99-webkvm-hosts.cfg"

// cloudInitModulesNoHosts is the cloud-init module list with update_etc_hosts
// removed. update_etc_hosts rewrites /etc/hosts on every boot and maps the own
// hostname to 127.0.1.1, which breaks pcs cluster formation. Verified on Debian
// 13 (cloud-init 25.1.4) across three reboots.
var cloudInitModulesNoHosts = []string{
	"seed_random", "bootcmd", "write-files", "growpart", "resizefs",
	"disk_setup", "mounts", "set_hostname", "update_hostname",
	"ca-certs", "rsyslog", "users-groups", "ssh",
}

// CloudInitHostsDropIn returns the drop-in content that keeps cloud-init from
// rewriting /etc/hosts.
func CloudInitHostsDropIn() string {
	var b strings.Builder
	b.WriteString("# WebKVM HA: keep cloud-init from rewriting /etc/hosts on every boot.\n")
	b.WriteString("# update_etc_hosts removed; the own hostname must map to the real address.\n")
	b.WriteString("cloud_init_modules:\n")
	for _, m := range cloudInitModulesNoHosts {
		b.WriteString(" - " + m + "\n")
	}
	return b.String()
}

// CorrectHostsContent returns /etc/hosts content in which hostname resolves to
// realIP: loopback and link-local entries for the own hostname are removed and
// a single "realIP hostname" line is ensured. Other lines are kept unchanged.
// It reports whether anything changed. Invalid realIP leaves content untouched.
func CorrectHostsContent(content, hostname string, realIP netip.Addr) (string, bool) {
	if hostname == "" || !realIP.IsValid() || realIP.IsLoopback() || realIP.IsLinkLocalUnicast() {
		return content, false
	}
	want := realIP.String() + " " + hostname
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines)+1)
	changed := false
	have := false
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(line, "#") || !containsField(fields[1:], hostname) {
			out = append(out, line)
			continue
		}
		addr, err := netip.ParseAddr(fields[0])
		if err != nil {
			out = append(out, line)
			continue
		}
		if addr == realIP && !have {
			have = true
			out = append(out, line)
			continue
		}
		if addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr != realIP {
			changed = true
			continue
		}
		out = append(out, line)
	}
	if !have {
		changed = true
		out = append(out, want)
	}
	if !changed {
		return content, false
	}
	return strings.Join(out, "\n"), true
}

func containsField(fields []string, s string) bool {
	for _, f := range fields {
		if f == s {
			return true
		}
	}
	return false
}

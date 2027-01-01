package cloudinit

import (
	"fmt"
	"strings"
)

// freeBSDNetworkConfig is the network-config for nuageinit, or "" to leave the
// image as it is, which already asks for DHCP on every card.
//
// nuageinit stops at the first match without a card, and with it go the runcmd
// and write_files that come later. So a card is matched only by its address,
// and never renamed: without an address the key is the name of the card.
func freeBSDNetworkConfig(cfg Config) string {
	static := false
	for _, n := range cfg.Networks {
		static = static || n.IPv4 != "" || n.IPv6 != ""
	}
	if cfg.KeepNetwork || !static {
		return ""
	}
	var b strings.Builder
	b.WriteString("version: 2\nethernets:\n")
	for i, n := range cfg.Networks {
		iface := n.Interface
		if iface == "" {
			iface = fmt.Sprintf("eth%d", i)
		}
		if mac := cfg.macOf(iface); mac != "" {
			fmt.Fprintf(&b, "  card%d:\n    match:\n      macaddress: %s\n", i, yamlSingleQuote(strings.ToLower(mac)))
		} else {
			// virtio cards are vtnet0, vtnet1...
			fmt.Fprintf(&b, "  %s:\n", strings.Replace(iface, "eth", "vtnet", 1))
		}
		if n.IPv4 == "" && n.IPv6 == "" {
			b.WriteString("    dhcp4: true\n")
			continue
		}
		b.WriteString("    addresses:\n")
		for _, a := range []string{n.IPv4, n.IPv6} {
			if a != "" {
				fmt.Fprintf(&b, "      - %s\n", yamlSingleQuote(a))
			}
		}
		if n.Gateway4 != "" {
			fmt.Fprintf(&b, "    gateway4: %s\n", yamlSingleQuote(n.Gateway4))
		}
		if n.Gateway6 != "" {
			fmt.Fprintf(&b, "    gateway6: %s\n", yamlSingleQuote(n.Gateway6))
		}
	}
	return b.String()
}

// freeBSDResolvConf is the cloud-config that writes the DNS servers of the
// static cards. In network-config they are lost: nuageinit leaves an empty
// resolv.conf, and resolvconf refuses to change a file that it did not write.
func freeBSDResolvConf(cfg Config) string {
	if freeBSDNetworkConfig(cfg) == "" {
		return ""
	}
	var search []string
	var servers strings.Builder
	for _, n := range cfg.Networks {
		for _, d := range n.DNS {
			if d = strings.TrimSpace(d); d != "" {
				servers.WriteString("      nameserver " + d + "\n")
			}
		}
		for _, d := range n.Search {
			if d = strings.TrimSpace(d); d != "" {
				search = append(search, d)
			}
		}
	}
	if servers.Len() == 0 {
		return ""
	}
	doc := "write_files:\n  - path: /etc/resolv.conf\n    content: |\n"
	if len(search) > 0 {
		doc += "      search " + strings.Join(search, " ") + "\n"
	}
	// After the content: joining documents trims the end of each one.
	return doc + servers.String() + "    permissions: '0644'\n"
}

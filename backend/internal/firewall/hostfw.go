package firewall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"webkvm/internal/sysutil"
)

// The guests go through the firewall of the host as well as through the table of
// WebKVM, and what one accepts the other can still drop: Docker makes DROP the
// policy of FORWARD, ufw drops what it does not know, DHCP included, and
// firewalld rejects what is not in the zone of the interface. So the networks of
// WebKVM get a chain of their own in iptables, which is what Docker and ufw use,
// and a zone of their own in firewalld.

// GuestNet is a network of the host with guests in it.
type GuestNet struct {
	Name string
	// NAT networks go out through the host.
	NAT bool
	// DHCP networks ask the host for their addresses.
	DHCP bool
}

// SetGuestNets wires the networks. Call it before the first Apply.
func (m *Manager) SetGuestNets(p func() []GuestNet) {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.guestNets = p
}

// Replaced by tests.
var (
	hostRunner   sysutil.CommandRunner = sysutil.DefaultRunner
	firewalldDir                       = "/etc/firewalld"
)

const (
	hostTimeout  = 30 * time.Second
	inputChain   = "WEBKVM-INPUT"
	forwardChain = "WEBKVM-FORWARD"
	natZone      = "webkvm"
	isolatedZone = "webkvm-isolated"
)

// letGuestsThrough opens the firewall of the host to the networks of WebKVM.
// Where it cannot, the rules of WebKVM are good and the log says it.
func (m *Manager) letGuestsThrough() {
	if m.guestNets == nil {
		return
	}
	nets := m.guestNets()
	err := applyIPTables(iptablesRules(nets))
	m.chainsOK = err == nil
	if err != nil {
		m.logger.Warn("firewall_host_not_opened", "with", "iptables", "err", err)
	}
	if err := m.applyFirewalld(nets); err != nil {
		m.logger.Warn("firewall_host_not_opened", "with", "firewalld", "err", err)
	}
}

// iptablesRules renders the two chains for iptables-restore.
func iptablesRules(nets []GuestNet) string {
	var in, fwd strings.Builder
	for _, n := range nets {
		if n.DHCP {
			fmt.Fprintf(&in, "-A %s -i %s -p udp --dport 67 -j ACCEPT\n", inputChain, n.Name)
			// Incus answers names too.
			fmt.Fprintf(&in, "-A %s -i %s -p udp --dport 53 -j ACCEPT\n", inputChain, n.Name)
			fmt.Fprintf(&in, "-A %s -i %s -p tcp --dport 53 -j ACCEPT\n", inputChain, n.Name)
		}
		// Between the guests, where bridges go through iptables (br_netfilter).
		fmt.Fprintf(&fwd, "-A %s -i %s -o %s -j ACCEPT\n", forwardChain, n.Name, n.Name)
		if n.NAT {
			fmt.Fprintf(&fwd, "-A %s -i %s -j ACCEPT\n", forwardChain, n.Name)
			fmt.Fprintf(&fwd, "-A %s -o %s -m conntrack --ctstate RELATED,ESTABLISHED,DNAT -j ACCEPT\n", forwardChain, n.Name)
		}
	}
	return fmt.Sprintf("*filter\n:%s - [0:0]\n:%s - [0:0]\n%s%sCOMMIT\n", inputChain, forwardChain, in.String(), fwd.String())
}

// applyIPTables replaces the chains and has them looked at first.
func applyIPTables(rules string) error {
	f, err := os.CreateTemp("", "webkvm-iptables-*.rules")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(rules)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	out, err := hostRunner.RunWithTimeout("iptables-restore", hostTimeout, "--noflush", "-w", "5", f.Name())
	if errors.Is(err, exec.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("iptables-restore: %w: %s", err, strings.TrimSpace(string(out)))
	}
	for from, to := range map[string]string{"INPUT": inputChain, "FORWARD": forwardChain} {
		if jumpThere(from, to) {
			continue
		}
		if out, err := hostRunner.RunWithTimeout("iptables", hostTimeout, "-w", "5", "-I", from, "1", "-j", to); err != nil {
			return fmt.Errorf("iptables -I %s: %w: %s", from, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func jumpThere(from, to string) bool {
	_, err := hostRunner.RunWithTimeout("iptables", hostTimeout, "-w", "5", "-C", from, "-j", to)
	return err == nil || errors.Is(err, exec.ErrNotFound)
}

// rulesThere tells whether nobody removed what the last apply left, and there is
// no firewalld since.
func (m *Manager) rulesThere() bool {
	if out, err := hostRunner.RunWithTimeout("nft", hostTimeout, "list", "chain", "ip", "webkvm", "input"); err != nil {
		return !bytes.Contains(bytes.ToLower(out), []byte("no such file"))
	}
	m.rulesMu.Lock()
	chains, zones := m.chainsOK, m.sawFirewalld
	m.rulesMu.Unlock()
	if chains && (!jumpThere("INPUT", inputChain) || !jumpThere("FORWARD", forwardChain)) {
		return false
	}
	return m.guestNets == nil || zones || !hasFirewalld()
}

type zone struct {
	name, target string
	nets         []string
}

func (z zone) path() string { return filepath.Join(firewalldDir, "zones", z.name+".xml") }

// xml has the guests ask for addresses and names and ping, and no other service
// of the host. A NAT network goes out with the target ACCEPT, which without the
// last rule would open the whole host to it, too.
func (z zone) xml() string {
	var b strings.Builder
	fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<!-- Written by WebKVM. -->\n<zone%s>\n  <short>%s</short>\n", z.target, z.name)
	b.WriteString("  <description>Guests of WebKVM. WebKVM writes this file again when its networks change.</description>\n")
	for _, n := range z.nets {
		fmt.Fprintf(&b, "  <interface name=\"%s\"/>\n", n)
	}
	b.WriteString("  <service name=\"dhcp\"/>\n  <service name=\"dns\"/>\n  <protocol value=\"icmp\"/>\n  <protocol value=\"ipv6-icmp\"/>\n")
	b.WriteString("  <rule priority=\"32767\">\n    <reject/>\n  </rule>\n</zone>\n")
	return b.String()
}

func zonesOf(nets []GuestNet) []zone {
	zones := []zone{{name: natZone, target: ` target="ACCEPT"`}, {name: isolatedZone}}
	for _, n := range nets {
		switch {
		case n.NAT:
			zones[0].nets = append(zones[0].nets, n.Name)
		case n.DHCP:
			zones[1].nets = append(zones[1].nets, n.Name)
		}
	}
	return zones
}

var interfaceRE = regexp.MustCompile(`\s*<interface name="([^"]*)"\s*/>`)

func interfacesIn(xml string) []string {
	var out []string
	for _, m := range interfaceRE.FindAllStringSubmatch(xml, -1) {
		out = append(out, m[1])
	}
	slices.Sort(out)
	return out
}

// file is the zone with its networks. What the administrator added to it stays.
func (z zone) file() (text string, changed bool) {
	data, err := os.ReadFile(z.path())
	if err != nil || !strings.Contains(string(data), "</zone>") {
		return z.xml(), true
	}
	want := slices.Sorted(slices.Values(z.nets))
	if slices.Equal(interfacesIn(string(data)), want) {
		return "", false
	}
	var in strings.Builder
	for _, n := range want {
		fmt.Fprintf(&in, "  <interface name=\"%s\"/>\n", n)
	}
	return strings.Replace(interfaceRE.ReplaceAllString(string(data), ""), "</zone>", in.String()+"</zone>", 1), true
}

func hasFirewalld() bool {
	_, err := os.Stat(firewalldDir)
	return err == nil
}

// inOtherZones are the interfaces that somebody put in another zone. They stay
// there, and firewalld does not take one that is in two.
func inOtherZones() []string {
	var out []string
	files, _ := filepath.Glob(filepath.Join(firewalldDir, "zones", "*.xml"))
	for _, f := range files {
		if name := strings.TrimSuffix(filepath.Base(f), ".xml"); name == natZone || name == isolatedZone {
			continue
		}
		if data, err := os.ReadFile(f); err == nil {
			out = append(out, interfacesIn(string(data))...)
		}
	}
	return out
}

func firewallCmd(args ...string) (string, error) {
	out, err := hostRunner.RunWithTimeout("firewall-cmd", hostTimeout, args...)
	if err != nil {
		return "", fmt.Errorf("firewall-cmd %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// applyFirewalld writes the zones, which firewalld reads when it starts, and
// tells one that is running. They are not set with --permanent: for a bridge
// that NetworkManager sees, that makes it save a connection of its own.
func (m *Manager) applyFirewalld(nets []GuestNet) error {
	if m.sawFirewalld = hasFirewalld(); !m.sawFirewalld {
		return nil
	}
	taken := inOtherZones()
	nets = slices.DeleteFunc(slices.Clone(nets), func(n GuestNet) bool { return slices.Contains(taken, n.Name) })
	zones, changed := zonesOf(nets), false
	for _, z := range zones {
		text, differs := z.file()
		if !differs {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(z.path()), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(z.path(), []byte(text), 0o644); err != nil {
			return err
		}
		changed = true
	}
	if !changed && m.zonesOK {
		return nil
	}
	if _, err := hostRunner.Run(context.Background(), "systemctl", "is-active", "--quiet", "firewalld"); err != nil {
		return nil // it reads the files when it starts
	}
	known, err := firewallCmd("--get-zones")
	if err != nil {
		return err
	}
	for _, z := range zones {
		if !slices.Contains(strings.Fields(known), z.name) {
			if _, err := firewallCmd("--reload"); err != nil {
				return err
			}
			break
		}
	}
	for _, z := range zones {
		now, err := firewallCmd("--zone="+z.name, "--list-interfaces")
		if err != nil {
			return err
		}
		has := strings.Fields(now)
		for _, n := range z.nets {
			if !slices.Contains(has, n) {
				if _, err := firewallCmd("--zone="+z.name, "--change-interface="+n); err != nil {
					return err
				}
			}
		}
		for _, n := range has {
			if !slices.Contains(z.nets, n) {
				if _, err := firewallCmd("--zone="+z.name, "--remove-interface="+n); err != nil {
					return err
				}
			}
		}
	}
	m.zonesOK = true
	return nil
}

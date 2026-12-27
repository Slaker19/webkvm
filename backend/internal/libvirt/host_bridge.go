package libvirt

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

func zimaHost() bool { return os.Getenv("WEBKVM_ZIMAOS") == "1" }

// isLinuxBridge reports whether the given interface name exists on
// the host AND is itself a Linux bridge (i.e. /sys/class/net/<name>/bridge
// is a directory). It is used by CreateNetwork to validate that a
// forward=bridge network is actually wired to a bridge, not to a
// raw ethernet or wireless device.
func isLinuxBridge(name string) bool {
	if name == "" || strings.Contains(name, "/") || strings.Contains(name, "..") || strings.Contains(name, "\\") {
		return false
	}
	_, err := os.Stat("/sys/class/net/" + name + "/bridge") // lgtm[go/path-injection] - name validated above
	return err == nil
}

// errNoPhysicalBridge is the fatal error when the host has no physical
// Linux bridge. Mirrors compute.ErrNoPhysicalBridge (libvirt cannot import
// compute without a cycle).
var errNoPhysicalBridge = errors.New("no network was chosen, and this host has no bridge on its LAN to use instead: choose a network, or make one under Networks")

// ErrNetworkOfOMV is returned for a bridge on a card that OpenMediaVault
// manages: it writes the network configuration of its host again on every
// change, and the host would lose the address that went to the bridge.
var ErrNetworkOfOMV = errors.New("OpenMediaVault manages this card: make the bridge in its web, in Network > Interfaces, and WebKVM will use it")

// Replaced by tests.
var omvConfig = "/etc/openmediavault/config.xml"

// omvManages tells whether a card is in the configuration of OpenMediaVault, or
// has an address on a host that has it.
func omvManages(card string) bool {
	conf, err := os.ReadFile(omvConfig)
	if err != nil {
		return false
	}
	return strings.Contains(string(conf), "<devicename>"+card+"</devicename>") || bridgeIPv4(card) != ""
}

// IsManagedBridge reports whether the given Linux bridge name is the
// host's primary/protected bridge. The API refuses to delete it (and
// the UI greys out the delete button) so a stray click can't silently
// remove the bridge that holds the host's LAN IP — tearing it down
// without a replacement is the same as yanking the network cable.
//
// Two independent checks, either of which protects a bridge:
//  1. Its name matches one of the well-known primary-bridge names
//     scripts/setup-network.sh creates by default ("vmbr0") or the
//     older "br0" convention.
//  2. It currently carries the host's default route — a dynamic
//     safety net so a renamed/custom primary bridge is still protected
//     even if its name doesn't match #1 (this also catches the case
//     that motivated this check: setup-network.sh's real default is
//     "vmbr0", but this function used to only recognize "br0").
func IsManagedBridge(name string) bool {
	if zimaHost() && name == "virbr0" {
		return true
	}
	if name == "vmbr0" || name == "br0" {
		return true
	}
	return carriesDefaultRoute(name) && !tookHostAddress(name)
}

// tookHostAddress reports whether WebKVM made a bridge that took the address of
// a card of the host. Deleting it gives the address and the route back.
func tookHostAddress(name string) bool {
	if netStoreVar == nil {
		return false
	}
	rec, ok := netStoreVar.Get(name)
	return ok && rec.Kind == "direct" && rec.MovedIPv4 != ""
}

// defaultRoute is the way out of the host through one of its interfaces.
type defaultRoute struct {
	gateway string
	metric  int
}

// parseDefaultRoute finds in /proc/net/route the default route of an interface.
func parseDefaultRoute(table, iface string) (defaultRoute, bool) {
	for line := range strings.Lines(table) {
		f := strings.Fields(line)
		if len(f) < 8 || f[0] != iface || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		gw, err := strconv.ParseUint(f[2], 16, 32)
		metric, merr := strconv.Atoi(f[6])
		if err != nil || merr != nil || gw == 0 {
			continue
		}
		return defaultRoute{net.IPv4(byte(gw), byte(gw>>8), byte(gw>>16), byte(gw>>24)).String(), metric}, true
	}
	return defaultRoute{}, false
}

func defaultRouteOf(iface string) (defaultRoute, bool) {
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return defaultRoute{}, false
	}
	return parseDefaultRoute(string(data), iface)
}

// before is the same route ahead of this one. The DHCP client of the card puts
// its own back when it renews the address, and that one leads nowhere while the
// card is in a bridge.
func (r defaultRoute) before() defaultRoute {
	return defaultRoute{r.gateway, max(r.metric-1, 0)}
}

func (r defaultRoute) add(iface string) error {
	out, err := bootRunner.RunWithTimeout("ip", bootTimeout, "route", "append", "default", "via", r.gateway, "dev", iface, "metric", strconv.Itoa(r.metric))
	if err != nil {
		return fmt.Errorf("default route by %s through %s: %w (%s)", r.gateway, iface, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// carriesDefaultRoute reports whether the given interface is the one
// the host's default route goes through (i.e. removing it would cut
// the host off its own gateway).
func carriesDefaultRoute(name string) bool {
	out, err := exec.Command("ip", "-4", "route", "show", "default").Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		for i, f := range fields {
			if f == "dev" && i+1 < len(fields) && fields[i+1] == name {
				return true
			}
		}
	}
	return false
}

// defaultUplink returns the interface name the host's default route
// goes through (e.g. "eth0"), or "" if there is none. Used to scope a
// NAT bridge's masquerade rule to the real internet-facing interface.
func defaultUplink() string {
	out, err := exec.Command("ip", "-4", "route", "show", "default").Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	for i, f := range fields {
		if f == "dev" && i+1 < len(fields) {
			return fields[i+1]
		}
	}
	return ""
}

// mainBridge returns the host's primary Linux bridge: "vmbr0" (Proxmox
// convention), then "br0", then the first Linux bridge found. Empty when
// the host has no Linux bridges. This is the bridge WebKVM wires default
// networks to so VMs and containers share the same physical L2 (Proxmox
// philosophy) instead of isolated NAT.
func mainBridge() string {
	all := listLinuxBridges()
	// A bridge that already carries a physical/bond port is the host's LAN
	// bridge regardless of its name (br0 and vmbr0 are only conventions).
	for _, b := range all {
		for _, s := range readBridgeSlaves(b) {
			if isPhysicalOrBondInterface(s) {
				return b
			}
		}
	}
	for _, preferred := range []string{"vmbr0", "br0"} {
		if isLinuxBridge(preferred) {
			return preferred
		}
	}
	if len(all) > 0 {
		return all[0]
	}
	return ""
}

// listLinuxBridges returns the names of every Linux bridge present
// on the host, sorted alphabetically. libvirt-managed default bridges
// (virbr*), Docker-managed bridges (docker0, br-*, br-webkvm, etc.)
// and L2-only plumbing (lxdbr*, br-*) are excluded so the list is a
// clean set of "real" bridges a user might want to wire VMs to. The
// result is intended for error messages, so a small list is fine;
// callers that need the full set (slaves, IPs, etc.) should use
// api.ListHostBridges instead.
func listLinuxBridges() []string {
	entries, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return nil
	}
	out := []string{}
	for _, e := range entries {
		name := e.Name()
		// Docker's own bridges are not guest networks: docker0 and the
		// auto-generated br-<12 hex>. Other names (br-lan, virbr0,
		// incusbr0, …) are real Linux bridges and must stay visible;
		// ownership, not the name, decides whether WebKVM may edit them.
		if name == "docker0" || isDockerBridgeName(name) {
			continue
		}
		if _, err := os.Stat("/sys/class/net/" + name + "/bridge"); err == nil {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

var dockerBridgeRE = regexp.MustCompile(`^br-[0-9a-f]{12}$`)

func isDockerBridgeName(name string) bool { return dockerBridgeRE.MatchString(name) }

// isPhysicalInterface reports whether name is a real physical (or
// wireless) network interface on the host: it has a backing device
// (/sys/class/net/<name>/device exists) and is not itself a Linux
// bridge. Used by CreateNetwork to validate a kind=="direct" network's
// target interface, and by DeleteNetwork to tell a deliberately-
// enslaved physical NIC (safe to release) apart from a VM/container's
// virtual tap (must block deletion).
func isPhysicalInterface(name string) bool {
	if name == "" || strings.Contains(name, "/") || strings.Contains(name, "..") || strings.Contains(name, "\\") {
		return false
	}
	base := "/sys/class/net/" + name // lgtm[go/path-injection] - name validated above
	if _, err := os.Stat(base + "/bridge"); err == nil {
		return false
	}
	_, err := os.Stat(base + "/device")
	return err == nil
}

// isBondInterface reports whether name is a Linux bonding interface
// (/sys/class/net/<name>/bonding exists) and is not a bridge.
func isBondInterface(name string) bool {
	if name == "" || strings.Contains(name, "/") || strings.Contains(name, "..") || strings.Contains(name, "\\") {
		return false
	}
	base := "/sys/class/net/" + name
	if _, err := os.Stat(base + "/bridge"); err == nil {
		return false
	}
	_, err := os.Stat(base + "/bonding")
	return err == nil
}

// isPhysicalOrBondInterface reports whether name is a physical NIC or a bonding interface.
func isPhysicalOrBondInterface(name string) bool {
	return isPhysicalInterface(name) || isBondInterface(name)
}

// readBridgeSlaves lists the port names attached to a Linux bridge
// (the entries in /sys/class/net/<bridge>/brif/). name is always either
// a real bridge name freshly enumerated from the kernel, or one already
// validated by isLinuxBridge/validBridgeName in the caller (same
// invariant as networkView in network.go).
func readBridgeSlaves(name string) []string {
	if name == "" || strings.Contains(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") {
		return nil
	}
	entries, err := os.ReadDir("/sys/class/net/" + name + "/brif") // lgtm[go/path-injection] - name validated, see func comment
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// dummyNameFor returns the synthetic carrier-dummy name a bridge is
// created with (see CreateNetwork), truncated to fit IFNAMSIZ.
func dummyNameFor(bridge string) string {
	dummy := bridge + "-d"
	if len(dummy) > 15 {
		dummy = bridge[:13] + "-d"
	}
	return dummy
}

// createDirectBridge enslaves a real physical/wireless interface into
// a NEW Linux bridge (kind=="direct"): the equivalent of the host's
// own vmbr0, but under whatever name the caller picks. It shells out
// to `ip` because iproute2 is the canonical way to manage bridges on
// Linux.
//
// Returns the IPv4 CIDR that was moved off iface (so the caller can
// persist it and restore it on delete), or "" if iface had none.
func createDirectBridge(name, iface string, vlanAware bool) (movedCIDR string, err error) {
	card, err := net.InterfaceByName(iface)
	if err != nil {
		return "", err
	}
	args := []string{"link", "add", "name", name}
	if len(card.HardwareAddr) == 6 {
		args = append(args, "address", card.HardwareAddr.String())
	}
	args = append(args, "type", "bridge")
	if out, cerr := bootRunner.RunWithTimeout("ip", bootTimeout, args...); cerr != nil {
		return "", fmt.Errorf("ip link add %s: %v: %s", name, cerr, strings.TrimSpace(string(out)))
	}

	// Move the IP from iface to the new bridge BEFORE attaching iface
	// as a slave. Doing it in this order keeps the host reachable on
	// the LAN throughout: the address is held in the bridge namespace
	// first, and iface only loses it once the bridge is already
	// holding it — never a window with no IP anywhere.
	route, hadRoute := defaultRouteOf(iface)
	moved, merr := moveIPv4ToBridge(iface, name)
	if merr != nil {
		if hadRoute {
			_ = route.add(iface)
		}
		exec.Command("ip", "link", "del", name).Run()
		return "", fmt.Errorf("move IP from %s to %s: %v", iface, name, merr)
	}

	cleanUp := func(reason error) (string, error) {
		exec.Command("ip", "link", "set", iface, "nomaster").Run()
		if moved != "" {
			_ = restoreIPv4FromBridge(name, iface, moved)
		}
		if hadRoute {
			_ = route.add(iface)
		}
		exec.Command("ip", "link", "set", name, "down").Run()
		exec.Command("ip", "link", "del", name).Run()
		return "", reason
	}

	if out, aerr := exec.Command("ip", "link", "set", iface, "master", name).CombinedOutput(); aerr != nil {
		return cleanUp(fmt.Errorf("ip link set %s master %s: %v: %s", iface, name, aerr, strings.TrimSpace(string(out))))
	}

	// Bug fix: bring the slave itself up. Re-parenting a DOWN interface
	// into a bridge does not implicitly bring it up on every kernel/
	// driver — without this the bridge is left in NO-CARRIER until an
	// operator manually runs `ip link set <iface> up`.
	if out, uerr := exec.Command("ip", "link", "set", iface, "up").CombinedOutput(); uerr != nil {
		return cleanUp(fmt.Errorf("ip link set %s up: %v: %s", iface, uerr, strings.TrimSpace(string(out))))
	}

	if out, berr := exec.Command("ip", "link", "set", name, "up").CombinedOutput(); berr != nil {
		return cleanUp(fmt.Errorf("ip link set %s up: %v: %s", name, berr, strings.TrimSpace(string(out))))
	}

	if vlanAware {
		exec.Command("ip", "link", "set", name, "type", "bridge", "vlan_filtering", "1").Run()
	}
	return moved, nil
}

// keepZone gives a bridge the firewalld zone of the card it took the address
// from. In the default one the host may be open or closed to other things.
func keepZone(iface, bridge string) {
	zone, err := bootRunner.RunWithTimeout("firewall-cmd", bootTimeout, "--get-zone-of-interface="+iface)
	if z := strings.TrimSpace(string(zone)); err == nil && z != "" {
		_, _ = bootRunner.RunWithTimeout("firewall-cmd", bootTimeout, "--zone="+z, "--change-interface="+bridge)
	}
}

// moveIPv4ToBridge transfers the first global IPv4 address (and its
// /prefix) from `from` to `to`, returning the moved CIDR (or "" if
// `from` had no global IPv4 — fine for setups where the bridge will be
// DHCP'd). The destination interface must already exist.
func moveIPv4ToBridge(from, to string) (string, error) {
	out, err := exec.Command("ip", "-4", "-o", "addr", "show", "dev", from, "scope", "global").Output()
	if err != nil {
		return "", fmt.Errorf("read %s IPs: %v", from, err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if !strings.Contains(line, " inet ") {
			continue
		}
		// Locate the CIDR by the "inet" keyword rather than by a fixed
		// column index. `ip -o addr` shifts its leading columns across
		// iproute2 versions and interface kinds (VLAN sub-interfaces,
		// bonded slaves, `eth0@if12` style names), and a miss here did
		// not fail loudly: the loop just `continue`d and the function
		// returned ("", nil) — SUCCESS with no address moved. The
		// caller then enslaved the physical interface to the bridge
		// believing the host IP had been migrated, and the machine
		// dropped off the network mid-operation.
		fields := strings.Fields(line)
		cidr := ""
		for i, f := range fields {
			if f == "inet" && i+1 < len(fields) {
				cidr = fields[i+1]
				break
			}
		}
		if cidr == "" {
			return "", fmt.Errorf("cannot locate the IPv4 address in `ip -o addr` output for %s: %q", from, line)
		}
		ip, ipnet, perr := net.ParseCIDR(cidr)
		if perr != nil {
			return "", fmt.Errorf("unparseable address %q for %s: %v", cidr, from, perr)
		}
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		prefix, _ := ipnet.Mask.Size()
		dest := fmt.Sprintf("%s/%d", ip.String(), prefix)
		// Add to the bridge first, then remove from the slave, to
		// keep connectivity throughout.
		if out, aerr := exec.Command("ip", "addr", "add", dest, "dev", to).CombinedOutput(); aerr != nil {
			return "", fmt.Errorf("ip addr add to %s: %v: %s", to, aerr, strings.TrimSpace(string(out)))
		}
		if out, derr := exec.Command("ip", "addr", "del", cidr, "dev", from).CombinedOutput(); derr != nil {
			exec.Command("ip", "addr", "del", dest, "dev", to).Run()
			return "", fmt.Errorf("ip addr del from %s: %v: %s", from, derr, strings.TrimSpace(string(out)))
		}
		return dest, nil // only one address can be primary anyway
	}
	return "", nil
}

// restoreIPv4FromBridge is the mirror of moveIPv4ToBridge, run when a
// "direct" network is deleted: it hands movedCIDR back to iface before
// releasing it from the bridge, so the physical NIC isn't left
// address-less. Best-effort — if the bridge's address was reassigned
// independently by the operator in the meantime, this is skipped by
// the caller (see DeleteNetwork).
func restoreIPv4FromBridge(bridge, iface, movedCIDR string) error {
	if movedCIDR == "" {
		return nil
	}
	if out, err := exec.Command("ip", "addr", "add", movedCIDR, "dev", iface).CombinedOutput(); err != nil {
		return fmt.Errorf("ip addr add %s to %s: %v: %s", movedCIDR, iface, err, strings.TrimSpace(string(out)))
	}
	exec.Command("ip", "addr", "del", movedCIDR, "dev", bridge).Run()
	return nil
}

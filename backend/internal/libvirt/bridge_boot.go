package libvirt

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"webkvm/internal/models"
	"webkvm/internal/netstore"
	"webkvm/internal/sysutil"
)

// A bridge made with `ip` is gone when the host restarts. WebKVM leaves on the
// host a script, and a unit that runs it before libvirt and Incus start their
// guests. They belong to the host and not to DATA_DIR: in an HA cluster that
// folder moves between nodes whose cards and addresses are not the same.

// Replaced by tests.
var (
	bootDir                           = "/etc/webkvm"
	bootUnitDir                       = "/etc/systemd/system"
	bootRunner  sysutil.CommandRunner = sysutil.DefaultRunner
)

const bootTimeout = 40 * time.Second

// ErrNetworkNotAtBoot is returned when a network that took the address of the
// host is asked to start with it: a mistake there leaves nobody able to get in.
var ErrNetworkNotAtBoot = errors.New("this network holds the address of the host, so it is not made again at boot: start it from the panel, or set the bridge up in the network configuration of the host")

// ErrNetworkOfHost is returned for the start at boot of a bridge WebKVM did
// not make.
var ErrNetworkOfHost = errors.New("this bridge belongs to the network configuration of the host, which decides when it starts")

type bridgeBoot struct {
	name      string
	nat       bool
	vlanAware bool
	mtu       int
	address   string
	gateway   string
	dummy     string
	ports     []string
	// macs are the addresses of the ports, to find a card whose name changed.
	macs map[string]string
	// up is false for a network that is made at boot but left stopped.
	up bool
	// manual is a network that is never made at boot.
	manual bool
}

func bootScriptPath(br string) string { return filepath.Join(bootDir, br+"-bridge.sh") }
func bootUnitName(br string) string   { return "webkvm-" + br + "-bridge.service" }
func bootUnitPath(br string) string   { return filepath.Join(bootUnitDir, bootUnitName(br)) }

// bootNameRE is narrower than what the kernel takes: the names go into a shell
// script.
var bootNameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,14}$`)

func safeBridgeName(br string) bool {
	return bootNameRE.MatchString(br) && !strings.Contains(br, "..")
}

const bootManual = "# Not made at boot: it holds the address of the host."

// findCard finds a card by its address: another one in the computer, or a new
// kernel, can change its name.
const findCard = `card() {
	for d in /sys/class/net/*/device; do
		d=${d%/device}
		if [ "$(cat "$d/address")" = "$1" ]; then echo "${d##*/}"; return; fi
	done
	return 1
}
`

func (b bridgeBoot) script() string {
	var s strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&s, format+"\n", args...) }
	line("#!/bin/sh")
	line("# Written by WebKVM: makes the network %s again when the host starts.", b.name)
	if b.manual {
		line(bootManual)
		line("exit 0")
		return s.String()
	}
	line("[ -e /sys/class/net/%s ] && exit 0", b.name)
	if len(b.macs) > 0 {
		s.WriteString(findCard)
	}
	line("set -e")
	line("ip link add name %s type bridge", b.name)
	if b.vlanAware {
		line("ip link set %s type bridge vlan_filtering 1", b.name)
	}
	if len(b.ports) > 1 {
		line("ip link set %s type bridge stp_state 1", b.name)
	}
	if b.dummy != "" {
		line("[ -e /sys/class/net/%s ] || ip link add %s type dummy", b.dummy, b.dummy)
		line("ip link set %s master %s", b.dummy, b.name)
		line("ip link set %s up", b.dummy)
	}
	for _, p := range b.ports {
		find := "false"
		if mac := b.macs[p]; mac != "" {
			find = "card " + mac
		}
		line("i=0; while [ ! -e /sys/class/net/%s ] && ! %s >/dev/null && [ $i -lt 30 ]; do sleep 1; i=$((i+1)); done", p, find)
		line("p=$(%s) || p=%s", find, p)
		line("if [ -e /sys/class/net/$p ]; then ip link set $p master %s; ip link set $p up", b.name)
		line("else echo 'the card %s is not on this host' >&2; fi", p)
	}
	if b.mtu > 0 {
		line("ip link set dev %s mtu %d", b.name, b.mtu)
	}
	if b.address != "" {
		line("ip addr add %s dev %s", b.address, b.name)
	}
	if b.nat {
		line("sysctl -q -w net.ipv4.ip_forward=1")
	}
	if b.up {
		line("ip link set %s up", b.name)
		if b.gateway != "" {
			line("ip route append default via %s dev %s metric 1024", b.gateway, b.name)
		}
	}
	return s.String()
}

func (b bridgeBoot) unit() string {
	return fmt.Sprintf(`[Unit]
Description=webkvm network %s
After=network-pre.target systemd-udevd.service
Before=network.target libvirtd.service virtqemud.service incus.service snap.lxd.daemon.service webkvm.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh %s

[Install]
WantedBy=multi-user.target
`, b.name, bootScriptPath(b.name))
}

// ErrVLANUnaware is returned for a VLAN tag on a bridge that ignores it: the VM
// would share the network with everybody while it looks apart.
var ErrVLANUnaware = errors.New("the network is not VLAN-aware, so a VLAN tag would not set the VM apart")

func bridgeFiltersVLANs(name string) bool {
	data, err := os.ReadFile("/sys/class/net/" + name + "/bridge/vlan_filtering") // lgtm[go/path-injection] - callers pass the name of an existing bridge
	return err == nil && strings.TrimSpace(string(data)) == "1"
}

// vlanWorks refuses a tag that the bridge would ignore.
func (c *Connector) vlanWorks(bridge string, tag *int) error {
	if tag == nil || *tag <= 0 || c.isRemote() || !isLinuxBridge(bridge) || bridgeFiltersVLANs(bridge) {
		return nil
	}
	return fmt.Errorf("bridge %q: %w", bridge, ErrVLANUnaware)
}

var vlanTagRE = regexp.MustCompile(`<vlan>\s*<tag id=['"](\d+)['"]`)

// cardVLANWorks is vlanWorks for the definition of a card.
func (c *Connector) cardVLANWorks(ifaceXML string) error {
	m := vlanTagRE.FindStringSubmatch(ifaceXML)
	if m == nil {
		return nil
	}
	tag, _ := strconv.Atoi(m[1])
	for _, br := range bridgesOf(ifaceXML) {
		if err := c.vlanWorks(br, &tag); err != nil {
			return err
		}
	}
	return nil
}

// cardAddress is the hardware address of a card, or nothing for a bond: the
// cards in it have the same.
func cardAddress(name string) string {
	dir := "/sys/class/net/" + name // lgtm[go/path-injection] - callers pass a checked name
	if _, err := os.Stat(dir + "/device"); err != nil {
		return ""
	}
	data, _ := os.ReadFile(dir + "/address")
	mac := strings.TrimSpace(string(data))
	if _, err := net.ParseMAC(mac); err != nil {
		return ""
	}
	return mac
}

// bootOf describes a bridge as it is now, so that the host makes the same one.
func bootOf(name string, up bool) bridgeBoot {
	b := bridgeBoot{name: name, address: bridgeIPv4(name), gateway: defaultGatewayFor(name), vlanAware: bridgeFiltersVLANs(name), up: up}
	for _, s := range readBridgeSlaves(name) {
		switch {
		case isCarrier(name, s):
			b.dummy = s
		case isPhysicalOrBondInterface(s) && safeBridgeName(s):
			b.ports = append(b.ports, s)
			if mac := cardAddress(s); mac != "" {
				if b.macs == nil {
					b.macs = map[string]string{}
				}
				b.macs[s] = mac
			}
		}
	}
	if netStoreVar != nil {
		if rec, ok := netStoreVar.Get(name); ok {
			b.nat = rec.Kind == "nat"
			b.mtu = rec.MTU
			b.manual = rec.MovedIPv4 != ""
		}
	}
	return b
}

// keepBridge leaves the bridge ready for the next start of the host.
func keepBridge(b bridgeBoot) error {
	if !safeBridgeName(b.name) {
		return fmt.Errorf("invalid bridge name %q", b.name)
	}
	if err := os.MkdirAll(bootDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(bootScriptPath(b.name), []byte(b.script()), 0o644); err != nil { // lgtm[go/path-injection] - name checked above
		return err
	}
	if b.manual {
		return nil
	}
	if err := os.WriteFile(bootUnitPath(b.name), []byte(b.unit()), 0o644); err != nil { // lgtm[go/path-injection] - name checked above
		return err
	}
	if out, err := bootRunner.RunWithTimeout("systemctl", bootTimeout, "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := bootRunner.RunWithTimeout("systemctl", bootTimeout, "enable", bootUnitName(b.name)); err != nil {
		return fmt.Errorf("enable the start at boot of %s: %w (%s)", b.name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// keepNewBridge is keepBridge for a network just made: it works already, so a
// host that cannot keep it is told in the log and in its start at boot.
func keepNewBridge(name string, autostart *bool) {
	if err := keepBridge(bootOf(name, autostart == nil || *autostart)); err != nil {
		slog.Default().Warn("network_not_kept_for_boot", "bridge", name, "err", err)
	}
}

func forgetBridge(name string) {
	if !safeBridgeName(name) {
		return
	}
	if _, err := os.Stat(bootUnitPath(name)); err == nil { // lgtm[go/path-injection] - name checked above
		_, _ = bootRunner.RunWithTimeout("systemctl", bootTimeout, "disable", "--now", bootUnitName(name))
		_ = os.Remove(bootUnitPath(name)) // lgtm[go/path-injection] - name checked above
		_, _ = bootRunner.RunWithTimeout("systemctl", bootTimeout, "daemon-reload")
	}
	_ = os.Remove(bootScriptPath(name)) // lgtm[go/path-injection] - name checked above
}

// bridgeKept tells whether this host knows how to make the bridge, and whether
// it starts it at boot.
func bridgeKept(name string) (kept, up bool) {
	if !safeBridgeName(name) {
		return false, false
	}
	data, err := os.ReadFile(bootScriptPath(name)) // lgtm[go/path-injection] - name checked above
	if err != nil {
		return false, false
	}
	return true, strings.Contains(string(data), "\nip link set "+name+" up\n")
}

// startsAtBoot is what the panel shows. A bridge WebKVM has no script for
// belongs to the host, except a direct one made before WebKVM kept them.
func startsAtBoot(name string) bool {
	if kept, up := bridgeKept(name); kept {
		return up
	}
	if netStoreVar != nil {
		if rec, ok := netStoreVar.Get(name); ok && rec.Kind == "direct" {
			return IsManagedBridge(name)
		}
	}
	return true
}

// setStartsAtBoot changes it.
func setStartsAtBoot(name string, on bool) error {
	b := bootOf(name, on)
	if b.manual {
		if !on {
			return nil
		}
		return ErrNetworkNotAtBoot
	}
	if kept, _ := bridgeKept(name); !kept {
		if netStoreVar == nil || IsManagedBridge(name) {
			return ErrNetworkOfHost
		}
		if rec, ok := netStoreVar.Get(name); !ok || rec.Kind != "direct" {
			return ErrNetworkOfHost
		}
	}
	return keepBridge(b)
}

// stoppedBridges are the networks this host knows how to make and are not
// there: one that is not made at boot, or whose unit failed.
func stoppedBridges() []string {
	files, _ := filepath.Glob(filepath.Join(bootDir, "*-bridge.sh"))
	var out []string
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), "-bridge.sh")
		if safeBridgeName(name) && !isLinuxBridge(name) {
			out = append(out, name)
		}
	}
	return out
}

// stoppedNetwork is the view of a network that has no bridge now.
func stoppedNetwork(name string) models.Network {
	n := models.Network{Name: name, Kind: "isolated", Bridge: name, Backend: "linux", Type: "bridge", Autostart: startsAtBoot(name)}
	if netStoreVar != nil {
		if rec, ok := netStoreVar.Get(name); ok {
			n.Kind, n.Interface, n.CIDR, n.Gateway = rec.Kind, rec.Interface, rec.CIDR, rec.Gateway
			n.DHCP = rec.DHCPStart != ""
			n.DHCPStart, n.DHCPEnd, n.DNS = rec.DHCPStart, rec.DHCPEnd, rec.DNS
			n.MTU, n.VLanAware, n.Reservations = rec.MTU, rec.VLanAware, rec.Reservations
		}
	}
	n.Forward = n.Kind
	markOwnership(&n)
	return n
}

// makeKeptBridge makes again a network that this host knows and lost.
func (c *Connector) makeKeptBridge(name string) error {
	b, err := os.ReadFile(bootScriptPath(name)) // lgtm[go/path-injection] - bridgeKept checked the name
	if err != nil {
		return err
	}
	if strings.Contains(string(b), bootManual) {
		rec := netstore.Record{}
		if netStoreVar != nil {
			rec, _ = netStoreVar.Get(name)
		}
		if rec.Interface == "" {
			return fmt.Errorf("bridge %q: %w", name, ErrNetworkNotFound)
		}
		_, err := c.createDirectNetwork(name, requestOf(rec))
		return err
	}
	if out, err := bootRunner.RunWithTimeout("/bin/sh", bootTimeout, bootScriptPath(name)); err != nil {
		_, _ = bootRunner.RunWithTimeout("ip", bootTimeout, "link", "del", name)
		return fmt.Errorf("make the bridge %q again: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// requestOf is the request that makes the network of a record. The address it
// took from the card is left out: the card may have another one today.
func requestOf(rec netstore.Record) models.CreateNetworkRequest {
	dhcp, vlan := rec.DHCPStart != "", rec.VLanAware
	req := models.CreateNetworkRequest{
		Name: rec.Name, Kind: rec.Kind, Interface: rec.Interface, Gateway: rec.Gateway, DNS: rec.DNS, MTU: rec.MTU,
		DHCP: &dhcp, DHCPStart: rec.DHCPStart, DHCPEnd: rec.DHCPEnd, Reservations: rec.Reservations, VLanAware: &vlan,
	}
	if rec.CIDR != rec.MovedIPv4 {
		req.CIDR = rec.CIDR
	}
	return req
}

// The NAT network that the installer makes (scripts/setup-network.sh).
const installerNetwork = "vmbr1"

// Up to 0.1.23 its port was called dummy0, it was made at boot in a different
// way on each distribution, and on the ones with NetworkManager it was not.
const installerOldPort = "dummy0"

// Replaced by tests.
var installerOldZone = "/etc/firewalld/zones/internal.xml"

var oldInstallerFiles = []string{
	"/etc/netplan/zz-webkvm-vmbr1.yaml", "/etc/systemd/system/webkvm-dummy0.service",
	"/etc/systemd/network/dummy0.netdev", "/etc/systemd/network/dummy0.network",
	"/etc/systemd/network/vmbr1.netdev", "/etc/systemd/network/vmbr1.network",
}

// isCarrier tells whether a port of a bridge is the dummy that keeps it up.
func isCarrier(bridge, port string) bool {
	return port == dummyNameFor(bridge) || (bridge == installerNetwork && port == installerOldPort)
}

// AdoptInstallerNetwork makes the NAT network of the installer one more of the
// networks of WebKVM, which applies its NAT and makes it again when the host
// starts. It does nothing where there is no such network, or once it is done.
func AdoptInstallerNetwork() {
	if netStoreVar == nil {
		return
	}
	_, known := netStoreVar.Get(installerNetwork)
	kept, up := bridgeKept(installerNetwork)
	if known && kept {
		return
	}
	raw, err := os.ReadFile(dhcpConfPath(installerNetwork))
	if err != nil && !kept {
		return
	}
	conf := string(raw)
	b := bootOf(installerNetwork, true)
	if b.dummy == "" {
		b.dummy = dummyNameFor(installerNetwork)
	}
	b.nat = true
	// 100.0.0.100,100.0.0.200,255.255.255.0,12h
	dhcp := strings.Split(dhcpOption(conf, "dhcp-range"), ",")
	if b.address == "" && len(dhcp) > 2 {
		if mask := net.ParseIP(dhcp[2]).To4(); mask != nil {
			ones, _ := net.IPMask(mask).Size()
			b.address = fmt.Sprintf("%s/%d", dhcpOption(conf, "listen-address"), ones)
		}
	}
	if _, _, err := net.ParseCIDR(b.address); err != nil {
		return
	}
	if !kept {
		if err := keepBridge(b); err != nil {
			slog.Default().Warn("network_not_kept_for_boot", "bridge", b.name, "err", err)
			return
		}
		for _, f := range oldInstallerFiles {
			if data, err := os.ReadFile(f); err == nil && strings.Contains(string(data), "Managed by webkvm") {
				if strings.HasSuffix(f, ".service") {
					_, _ = bootRunner.RunWithTimeout("systemctl", bootTimeout, "disable", filepath.Base(f))
				}
				_ = os.Remove(f)
			}
		}
		// It was in a zone that lets nobody out nor ask for an address.
		if data, err := os.ReadFile(installerOldZone); err == nil && strings.Contains(string(data), `<interface name="`+installerNetwork+`"`) {
			for _, args := range [][]string{{"--permanent"}, {}} {
				_, _ = bootRunner.RunWithTimeout("firewall-cmd", bootTimeout, append(args, "--zone=internal", "--remove-interface="+installerNetwork)...)
			}
		}
		up = true
	}
	if up && !isLinuxBridge(b.name) {
		if out, err := bootRunner.RunWithTimeout("/bin/sh", bootTimeout, bootScriptPath(b.name)); err != nil {
			slog.Default().Warn("network_not_made", "bridge", b.name, "err", err, "output", strings.TrimSpace(string(out)))
			return
		}
		if len(raw) > 0 {
			if err := startDHCP(b.name); err != nil {
				slog.Default().Warn("network_dhcp_not_started", "bridge", b.name, "err", err)
			}
		}
	}
	if !known {
		rec := netstore.Record{Name: b.name, Kind: "nat", CIDR: b.address}
		if len(dhcp) > 1 {
			rec.DHCPStart, rec.DHCPEnd = dhcp[0], dhcp[1]
			for opt := range strings.Lines(conf) {
				if v, ok := strings.CutPrefix(strings.TrimSpace(opt), "dhcp-option=option:dns-server,"); ok {
					rec.DNS = strings.Split(v, ",")
				}
			}
		}
		if err := netStoreVar.Save(rec); err != nil {
			slog.Default().Warn("network_not_recorded", "bridge", b.name, "err", err)
			return
		}
	}
	slog.Default().Info("network_adopted", "bridge", b.name, "address", b.address)
}

// GuestNetworks are the networks of this host with their kind, and whether
// their guests ask the host for an address, for the firewall.
func GuestNetworks() []models.Network {
	var out []models.Network
	for _, br := range listLinuxBridges() {
		n := models.Network{Name: br, Kind: "direct"}
		if strings.HasPrefix(br, "incusbr") || strings.HasPrefix(br, "lxdbr") {
			n.Kind, n.DHCP = "nat", true
		} else if netStoreVar != nil {
			if rec, ok := netStoreVar.Get(br); ok {
				n.Kind, n.DHCP = rec.Kind, rec.DHCPStart != ""
			}
		}
		out = append(out, n)
	}
	return out
}

// KeepNetworks covers the networks made before WebKVM kept them for the next
// start of the host: the ones that are there now and carry its dummy port.
func KeepNetworks() {
	if netStoreVar == nil {
		return
	}
	moveLeasesOutOfEtc()
	identifyGuestsByMAC()
	AdoptInstallerNetwork()
	for _, rec := range netStoreVar.All() {
		if rec.Kind == "direct" || !safeBridgeName(rec.Name) || !isLinuxBridge(rec.Name) {
			continue
		}
		if kept, _ := bridgeKept(rec.Name); kept {
			continue
		}
		b := bootOf(rec.Name, true)
		if b.dummy == "" {
			continue
		}
		if err := keepBridge(b); err != nil {
			slog.Default().Warn("network_not_kept_for_boot", "bridge", rec.Name, "err", err)
			continue
		}
		slog.Default().Info("network_kept_for_boot", "bridge", rec.Name)
	}
}

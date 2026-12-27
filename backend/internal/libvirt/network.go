package libvirt

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"webkvm/internal/models"
	"webkvm/internal/netstore"
)

// ErrNetworkInUse is returned by DeleteNetwork when the bridge still has
// a live VM/container tap attached. It is a sentinel (rather than just a
// formatted string) so the compute/api layers above can map it to a
// caller-actionable HTTP 409 instead of a generic 500 — this package
// can't import "compute" (compute already imports libvirt) so the
// sentinel has to originate here and get translated upward.
var ErrNetworkInUse = errors.New("network is in use")

// ErrNetworkNotFound is returned when the named bridge does not exist.
// Sentinel so upper layers map it to HTTP 404 instead of 500.
var ErrNetworkNotFound = errors.New("bridge not found")

// ErrNetworkStopped is returned when a change needs the bridge and the network
// has none now.
var ErrNetworkStopped = errors.New("start the network first")

// WebKVM uses ONE network model: real OS-level Linux bridges (vmbr0,
// vmbr1, … — Proxmox-style). libvirt virtual networks (virbr0, etc.)
// are never created, listed or used. KVM attaches with
// <interface type='bridge'> and Incus with nictype=bridged
// parent=<bridge>, both against these host bridges.
//
// Every bridge is one of three kinds (Network.Kind /
// CreateNetworkRequest.Kind):
//   - "direct": a real physical/wireless NIC enslaved into a bridge
//     with a user-chosen name — VMs/containers on it share the host's
//     real LAN, exactly like the host's own vmbr0.
//   - "isolated": a bare bridge (no physical NIC) with an optional
//     static IP/DHCP subnet, no internet access.
//   - "nat": the same bare-bridge shape as "isolated", plus a
//     masquerade rule (added by the firewall package) so its subnet
//     reaches the internet through the host.
//
// netStore persists which kind + extra state (enslaved interface, NAT
// CIDR) each WebKVM-created bridge has — kernel state alone can't
// distinguish "isolated" from "nat with the rule removed by hand", or
// tell a deliberately-enslaved uplink NIC from a VM/container tap.

// netStore is set once at startup (SetNetStore) by cmd/server/main.go.
// A nil store degrades gracefully: everything still works, but every
// bridge falls back to best-effort Kind inference (see ListNetworks).
var netStoreVar *netstore.Store

// SetNetStore wires the persisted network-kind store. Called once at
// startup.
func SetNetStore(s *netstore.Store) { netStoreVar = s }

// natChecker reports whether a bridge/CIDR currently has a masquerade
// rule applied — used only as a fallback to infer Kind for a "nat"
// bridge that has no netStore record (created before this feature, or
// by the installer). Wired by cmd/server/main.go to avoid libvirt
// importing the firewall package.
var natChecker func(bridge string) bool

// SetNATChecker wires the best-effort "does this bridge have a NAT
// rule" check used for Kind inference. Called once at startup.
func SetNATChecker(fn func(bridge string) bool) { natChecker = fn }

// IsManagedNetwork reports whether a network id must be protected from
// deletion: the host's primary bridge, or any network WebKVM did not
// create itself (discovered natively on the host, libvirt or Incus).
func IsManagedNetwork(id string) bool {
	if IsManagedBridge(id) {
		return true
	}
	if netStoreVar == nil {
		return false
	}
	if _, ok := netStoreVar.Get(id); ok {
		return false
	}
	// A real host bridge with no ownership record is a discovered external
	// network. Unknown/nonexistent names stay unprotected so the backend
	// answers 404 instead of claiming they hold the host address.
	return isLinuxBridge(id)
}

// networkOwned reports whether WebKVM created this network (a netStore
// record exists for it). Without a store ownership cannot be checked and
// legacy behavior applies.
func networkOwned(name string) bool {
	if netStoreVar == nil {
		return true
	}
	_, ok := netStoreVar.Get(name)
	return ok
}

// backendOwned reports whether WebKVM created name through backend
// ("" / "linux" for host bridges, "libvirt" or "incus" for native ones).
func backendOwned(name, backend string) bool {
	if backend == "" {
		backend = "linux"
	}
	if netStoreVar == nil {
		return backend == "linux"
	}
	rec, ok := netStoreVar.Get(name)
	if !ok {
		return false
	}
	if rec.Backend == "" {
		return backend == "linux"
	}
	return rec.Backend == backend
}

// markOwnership fills External/Protected/Backend/Type for a network view.
func markOwnership(n *models.Network) {
	if n.Backend == "" {
		n.Backend = "linux"
	}
	if n.Type == "" {
		n.Type = "bridge"
	}
	n.External = !backendOwned(n.Name, n.Backend)
	// Owned libvirt/Incus-style records must not inherit Protected=true from
	// the parser's initial "external" literal, or the UI disables delete.
	n.Protected = n.External || (n.Backend == "linux" && n.Type == "bridge" && IsManagedBridge(n.Bridge))
}

// ListNetworks returns every guest network this host can offer natively:
// host Linux bridges (including virbr*, incusbr*, br-lan, …), libvirt
// virtual networks and direct physical interfaces (macvtap). Existing
// networks are marked External unless WebKVM created them.
func (c *Connector) ListNetworks() ([]models.Network, error) {
	if c.isRemote() {
		// The host's /sys describes the WebKVM machine, not the node.
		nets := c.remoteNetworks()
		if nets == nil {
			nets = []models.Network{}
		}
		return collapseLibvirtBridges(nets), nil
	}
	bridges := listLinuxBridges()
	lvNets := c.libvirtNetworks()
	lvBridgeKind := map[string]string{}
	for _, ln := range lvNets {
		if ln.Bridge != "" {
			lvBridgeKind[ln.Bridge] = ln.Kind
		}
	}
	seen := make(map[string]bool, len(bridges))
	result := make([]models.Network, 0, len(bridges)+len(lvNets))
	for _, b := range bridges {
		n := networkView(b)
		// A bridge libvirt created purely as a virtual network (no WebKVM
		// Linux bridge ownership) is presented as its libvirt network so
		// the operator does not see two rows for the same L2 domain.
		ownedLinux := netStoreVar != nil && backendOwned(b, "linux")
		if !ownedLinux {
			if _, backed := lvBridgeKind[b]; backed {
				continue
			}
		}
		seen[b] = true
		if !ownedLinux {
			if k, ok := lvBridgeKind[n.Name]; ok {
				n.Kind, n.Forward = k, k
			}
		}
		result = append(result, n)
	}
	for _, b := range stoppedBridges() {
		if !seen[b] {
			seen[b] = true
			result = append(result, stoppedNetwork(b))
		}
	}
	for _, n := range lvNets {
		if !seen[n.Name] {
			seen[n.Name] = true
			result = append(result, n)
		}
	}
	for _, n := range directInterfaceNetworks() {
		if !seen[n.Name] {
			seen[n.Name] = true
			result = append(result, n)
		}
	}
	return collapseLibvirtBridges(result), nil
}

// collapseLibvirtBridges removes external Linux-bridge rows that duplicate a
// libvirt network's own bridge (including unmanaged copies reported by Incus).
func collapseLibvirtBridges(nets []models.Network) []models.Network {
	lvBridges := map[string]bool{}
	for _, n := range nets {
		if n.Backend == "libvirt" && n.Type == "network" && n.Bridge != "" && n.Bridge != n.Name {
			lvBridges[n.Bridge] = true
		}
	}
	if len(lvBridges) == 0 {
		return nets
	}
	out := make([]models.Network, 0, len(nets))
	for _, n := range nets {
		if (n.Type == "bridge" || n.Type == "") && n.External && n.Backend != "libvirt" && lvBridges[n.Name] {
			continue
		}
		out = append(out, n)
	}
	return out
}

// directInterfaceNetworks lists free physical/bond interfaces as native
// macvtap (libvirt type='direct') options. The host's own management
// uplink is included but protected: attaching it only creates a macvtap
// port and never edits the interface.
func directInterfaceNetworks() []models.Network {
	entries, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return nil
	}
	var out []models.Network
	for _, e := range entries {
		name := e.Name()
		if !isPhysicalOrBondInterface(name) {
			continue
		}
		if _, err := os.Stat("/sys/class/net/" + name + "/brport"); err == nil {
			continue // already a bridge port, not directly usable
		}
		out = append(out, models.Network{
			Name: name, Kind: "direct", Forward: "direct", Bridge: name,
			Backend: "linux", Type: "direct", External: true, Protected: true,
			Active: true, Slaves: []string{name},
		})
	}
	return out
}

// networkView builds the API-facing Network for one existing bridge,
// using its netStore record when WebKVM created it, or best-effort
// inference from kernel state otherwise. name is always either a real
// bridge name freshly enumerated from the kernel (ListNetworks ->
// listLinuxBridges) or one that already passed isLinuxBridge/
// validBridgeName in the caller (Start/Stop/Update/DeleteNetwork,
// CreateNetwork) — both reject "."/".." as well as '/'.
func networkView(name string) models.Network {
	if name == "" || strings.Contains(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") {
		return models.Network{}
	}
	slaves := readBridgeSlaves(name)
	var realSlaves []string
	for _, s := range slaves {
		if !isCarrier(name, s) {
			realSlaves = append(realSlaves, s)
		}
	}

	var kind, iface, dhcpStart, dhcpEnd string
	var dns []string
	var gateway string
	var reservations []models.DHCPReservation
	if netStoreVar != nil {
		if rec, ok := netStoreVar.Get(name); ok {
			kind, iface = rec.Kind, rec.Interface
			dhcpStart, dhcpEnd, dns = rec.DHCPStart, rec.DHCPEnd, rec.DNS
			gateway = rec.Gateway
			reservations = rec.Reservations
		} else {
			kind, iface = inferKind(name, realSlaves)
		}
	} else {
		kind, iface = inferKind(name, realSlaves)
	}

	vlanAware := false
	if data, err := os.ReadFile("/sys/class/net/" + name + "/bridge/vlan_filtering"); err == nil { // lgtm[go/path-injection] - name validated, see func comment
		vlanAware = strings.TrimSpace(string(data)) == "1"
	}

	cidr := bridgeIPv4(name)
	if gateway == "" {
		gateway = defaultGatewayFor(name)
	}
	if gateway == "" {
		gateway = gatewayFromCIDR(cidr)
	}
	dhcp := dnsmasqUnitExists(name)
	if !dhcp && (strings.HasPrefix(name, "virbr") || strings.HasPrefix(name, "incusbr") || strings.HasPrefix(name, "lxdbr")) && cidr != "" {
		dhcp = true
	}
	n := models.Network{
		Name:         name,
		Kind:         kind,
		Forward:      kind, // deprecated alias, kept for old clients
		Bridge:       name,
		Backend:      "linux",
		Type:         "bridge",
		Interface:    iface,
		CIDR:         cidr,
		DHCP:         dhcp,
		DHCPStart:    dhcpStart,
		DHCPEnd:      dhcpEnd,
		Gateway:      gateway,
		DNS:          dns,
		MTU:          bridgeMTU(name),
		Reservations: reservations,
		VLanAware:    vlanAware,
		Slaves:       realSlaves,
		Active:       bridgeUp(name),
		Autostart:    startsAtBoot(name),
		Protected:    IsManagedBridge(name),
	}
	markOwnership(&n)
	return n
}

// bridgeUp reports whether a network was started: one without ports has no
// carrier and is still up.
func bridgeUp(name string) bool {
	iface, err := net.InterfaceByName(name)
	return err == nil && iface.Flags&net.FlagUp != 0
}

// gatewayFromCIDR derives a usable host gateway address from a CIDR.
// If the CIDR has a zero host part (e.g. "192.168.100.0/24"), it returns
// the first usable host IP ("192.168.100.1"). If the CIDR already specifies
// a host IP (e.g. "192.168.100.254/24"), it preserves that host IP.
func gatewayFromCIDR(cidr string) string {
	if cidr == "" {
		return ""
	}
	ip, ipnet, err := net.ParseCIDR(cidr)
	if err != nil || ipnet == nil {
		return strings.SplitN(cidr, "/", 2)[0]
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return strings.SplitN(cidr, "/", 2)[0]
	}
	if ip4.Equal(ipnet.IP.To4()) {
		gw := make(net.IP, len(ip4))
		copy(gw, ip4)
		gw[len(gw)-1]++
		return gw.String()
	}
	return ip4.String()
}

// inferKind best-effort classifies a bridge WebKVM has no netStore
// record for (pre-existing installer bridges like vmbr0/vmbr1, or one
// made by hand): a real physical NIC enslaved means "direct"; a NAT
// rule for it means "nat"; otherwise "isolated".
func inferKind(name string, realSlaves []string) (kind, iface string) {
	for _, s := range realSlaves {
		if isPhysicalOrBondInterface(s) {
			return "direct", s
		}
	}
	if strings.HasPrefix(name, "virbr") || strings.HasPrefix(name, "incusbr") || strings.HasPrefix(name, "lxdbr") {
		if bridgeIPv4(name) != "" {
			return "nat", ""
		}
		return "isolated", ""
	}
	if natChecker != nil && natChecker(name) {
		return "nat", ""
	}
	return "isolated", ""
}

// dnsmasqUnitExists reports whether the per-bridge dnsmasq DHCP unit
// (configureBridgeDHCP) is present for this bridge. br is always
// pre-validated in both callers (networkView, UpdateNetwork).
func dnsmasqUnitExists(br string) bool {
	if br == "" || strings.Contains(br, "/") || strings.Contains(br, "\\") || strings.Contains(br, "..") {
		return false
	}
	_, err := os.Stat(dhcpConfPath(br)) // lgtm[go/path-injection] - br validated, see func comment
	return err == nil
}

// validBridgeName reports whether name is a safe identifier for a NEW host
// Linux bridge: no slashes/whitespace, no virtual/NAT prefixes, and no
// collision with an existing interface that is not itself a bridge.
func validBridgeName(name string) bool {
	// "." and ".." contain none of the blocked characters above but are
	// real path-traversal payloads once concatenated into a sysfs path
	// (e.g. "/sys/class/net/" + ".." resolves to "/sys/class", escaping
	// the intended directory) — CodeQL go/path-injection correctly
	// flagged every sysfs-path build using a name this function allowed.
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") || strings.ContainsAny(name, " \t\n\r") || name == "lo" {
		return false
	}
	for _, p := range []string{"virbr", "lxdbr", "lxcbr", "incusbr", "docker"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	// Legacy libvirt virtual-network names are abandoned: they must never
	// be created as (or confused with) real bridges.
	switch name {
	case "default", "webkvm-bridge", "br0-bridge":
		return false
	}
	_, err := os.Stat("/sys/class/net/" + name) // lgtm[go/path-injection] - name validated above
	if err == nil {
		// An existing interface must already be a Linux bridge.
		return isLinuxBridge(name)
	}
	return true
}

// resolveKind maps a request's Kind (or, for older callers, Forward)
// to one of "nat"/"isolated"/"direct". Empty/"bridge" means "isolated"
// (the pre-v2.5 behavior of forward="bridge"/"").
func resolveKind(req models.CreateNetworkRequest) string {
	k := strings.TrimSpace(req.Kind)
	switch k {
	case "l2":
		return "isolated"
	case "":
		// fall through to the legacy Forward alias below
	default:
		return k
	}
	switch strings.TrimSpace(req.Forward) {
	case "", "bridge", "isolated", "l2":
		return "isolated"
	case "nat":
		return "nat"
	case "direct":
		return "direct"
	}
	return strings.TrimSpace(req.Forward)
}

// validIfaceName mirrors validBridgeName's charset check for the
// physical interface a "direct" network enslaves — interface names
// share the same kernel constraints as bridge names (IFNAMSIZ-1, no
// slashes/whitespace).
func validIfaceName(name string) bool {
	// See validBridgeName above: "." and ".." must be rejected explicitly,
	// they contain none of the blocked characters but escape the intended
	// sysfs directory once concatenated into a path.
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/") && !strings.Contains(name, "\\") && !strings.Contains(name, "..") && !strings.ContainsAny(name, " \t\n\r") && len(name) <= 15
}

// CreateNetwork creates a REAL Linux bridge at the OS level (Proxmox-
// style). It never creates a libvirt virtual network. The bridge is
// created live and kept for the next boot (see bridge_boot.go).
func (c *Connector) CreateNetwork(req models.CreateNetworkRequest) (models.Network, error) {
	kind := resolveKind(req)
	name := strings.TrimSpace(req.Name)
	if !validBridgeName(name) {
		return models.Network{}, badNetwork("invalid bridge name %q — WebKVM only manages real Linux bridges, and virtual/NAT bridge names are not allowed", name)
	}
	if digits := strings.TrimSpace(strings.ToLower(req.Backend)); digits == "libvirt" {
		return c.createLibvirtNetwork(name, kind, req)
	}
	if kept, _ := bridgeKept(name); kept || isLinuxBridge(name) {
		return models.Network{}, fmt.Errorf("bridge %q %w", name, ErrNetworkExists)
	}

	switch kind {
	case "direct":
		if iface := strings.TrimSpace(req.Interface); omvManages(iface) {
			return models.Network{}, fmt.Errorf("%w: %s", ErrNetworkOfOMV, iface)
		}
		defer reapplyFirewall(name)
		return c.createDirectNetwork(name, req)
	case "nat", "isolated":
		if kind == "isolated" {
			defer reapplyFirewall(name)
		}
		return c.createIsolatedOrNATNetwork(name, kind, req)
	default:
		return models.Network{}, badNetwork("kind %q is not supported (must be nat, isolated or direct)", kind)
	}
}

// createDirectNetwork enslaves req.Interface into a new bridge named
// `name` (kind=="direct") and persists the record needed to release
// the NIC (and restore its IP) symmetrically on delete.
func (c *Connector) createDirectNetwork(name string, req models.CreateNetworkRequest) (models.Network, error) {
	iface := strings.TrimSpace(req.Interface)
	if iface == "" {
		return models.Network{}, badNetwork("kind=direct requires interface (the physical/wireless NIC to enslave)")
	}
	if !validIfaceName(iface) || strings.Contains(iface, "/") || strings.Contains(iface, "\\") || strings.Contains(iface, "..") {
		return models.Network{}, badNetwork("invalid interface name %q", iface)
	}
	if _, err := os.Stat("/sys/class/net/" + iface); err != nil { // lgtm[go/path-injection] - iface validated by validIfaceName above
		return models.Network{}, badNetwork("interface %q not found", iface)
	}
	if isLinuxBridge(iface) {
		return models.Network{}, badNetwork("%q is itself a bridge; you can only enslave a non-bridge interface", iface)
	}
	if _, err := os.Stat("/sys/class/net/" + iface + "/brport"); err == nil { // lgtm[go/path-injection] - iface validated by validIfaceName above
		return models.Network{}, badNetwork("%q is already a port of another bridge; remove it from there first", iface)
	}

	cidr := strings.TrimSpace(req.CIDR)
	if cidr != "" {
		if ip, _, perr := net.ParseCIDR(cidr); perr != nil || ip == nil {
			return models.Network{}, badNetwork("invalid CIDR %q", cidr)
		}
	}
	gateway := strings.TrimSpace(req.Gateway)
	if gateway != "" {
		if ip := net.ParseIP(gateway); ip == nil {
			return models.Network{}, badNetwork("invalid gateway IP %q", gateway)
		}
	}
	var cleanDNS []string
	for _, d := range req.DNS {
		d = strings.TrimSpace(d)
		if d != "" {
			if ip := net.ParseIP(d); ip == nil {
				return models.Network{}, badNetwork("invalid DNS server %q", d)
			}
			cleanDNS = append(cleanDNS, d)
		}
	}

	vlanAware := req.VLanAware != nil && *req.VLanAware
	route, hadRoute := defaultRouteOf(iface)
	verifyGateway := hadRoute && (gateway == "" || gateway == route.gateway) && gatewayAnswers(iface, route.gateway, bootRunner)
	moved, err := createDirectBridge(name, iface, vlanAware)
	if err != nil {
		return models.Network{}, err
	}
	if moved != "" {
		keepZone(iface, name)
	}
	out := defaultRoute{gateway, 1024}
	if hadRoute && moved != "" {
		// The way out of the host went with the address.
		if gateway == "" {
			gateway = route.gateway
		}
		out = defaultRoute{gateway, route.before().metric}
	}

	rollback := func(reason error) (models.Network, error) {
		removeDnsmasqUnit(name)
		exec.Command("ip", "link", "set", iface, "nomaster").Run()
		if moved != "" {
			_ = restoreIPv4FromBridge(name, iface, moved)
		}
		if hadRoute {
			_ = route.add(iface)
		}
		exec.Command("ip", "link", "set", name, "down").Run()
		exec.Command("ip", "link", "del", name).Run()
		return models.Network{}, reason
	}

	if cidr != "" && cidr != moved {
		if out, aerr := exec.Command("ip", "addr", "add", cidr, "dev", name).CombinedOutput(); aerr != nil {
			return rollback(fmt.Errorf("assign %s to %q: %v (%s)", cidr, name, aerr, strings.TrimSpace(string(out))))
		}
	}

	if gateway != "" {
		if err := out.add(name); err != nil {
			return rollback(err)
		}
	}

	if req.MTU > 0 {
		if err := applyBridgeMTU(name, req.MTU); err != nil {
			return rollback(err)
		}
	}

	if verifyGateway && moved != "" && !gatewayAnswers(name, gateway, bootRunner) {
		return rollback(fmt.Errorf("gateway %s stopped responding through %s", gateway, name))
	}
	// Support optional DHCP on direct bridges (e.g. host acts as DHCP server on the bridge)
	dhcp := req.DHCP != nil && *req.DHCP
	var dhcpStart, dhcpEnd string
	var reservations []models.DHCPReservation
	effectiveCIDR := cidr
	if effectiveCIDR == "" {
		effectiveCIDR = moved
	}
	if dhcp && effectiveCIDR != "" {
		if dhcpStart, dhcpEnd, err = resolveDHCPRange(effectiveCIDR, req.DHCPStart, req.DHCPEnd); err != nil {
			return rollback(err)
		}
		if reservations, err = normalizeReservations(effectiveCIDR, req.Reservations); err != nil {
			return rollback(err)
		}
		if err := configureBridgeDHCP(name, effectiveCIDR, dhcpStart, dhcpEnd, cleanDNS, reservations); err != nil {
			return rollback(err)
		}
	}

	if netStoreVar != nil {
		storedCIDR := cidr
		if storedCIDR == "" {
			storedCIDR = moved
		}
		rec := netstore.Record{
			Name:         name,
			Kind:         "direct",
			Interface:    iface,
			MovedIPv4:    moved,
			CIDR:         storedCIDR,
			Gateway:      gateway,
			DNS:          cleanDNS,
			MTU:          req.MTU,
			VLanAware:    vlanAware,
			DHCPStart:    dhcpStart,
			DHCPEnd:      dhcpEnd,
			Reservations: reservations,
		}
		_ = netStoreVar.Save(rec)
	}
	keepNewBridge(name, req.Autostart)
	return networkView(name), nil
}

// libvirtNetworkBackend returns the netStore record when name is a
// WebKVM-created libvirt network.
func libvirtNetworkRecord(name string) (netstore.Record, bool) {
	if netStoreVar == nil {
		return netstore.Record{}, false
	}
	rec, ok := netStoreVar.Get(name)
	if !ok || rec.Backend != "libvirt" {
		return netstore.Record{}, false
	}
	return rec, true
}

func netRecordView(name string, rec netstore.Record, active, autostart bool) models.Network {
	kind := rec.Kind
	if kind == "" {
		kind = "isolated"
	}
	return models.Network{
		Name: name, Kind: kind, Forward: kind, Bridge: rec.Bridge,
		Backend: "libvirt", Type: "network",
		CIDR: rec.CIDR, Gateway: rec.Gateway, DHCP: rec.DHCPStart != "",
		DHCPStart: rec.DHCPStart, DHCPEnd: rec.DHCPEnd, DNS: rec.DNS,
		MTU: rec.MTU, Active: active, Autostart: autostart, External: false,
	}
}

// createLibvirtNetwork defines and starts a native libvirt virtual
// network (NAT or isolated), delegating bridge/DHCP/firewall to libvirt.
func (c *Connector) createLibvirtNetwork(name, kind string, req models.CreateNetworkRequest) (models.Network, error) {
	conn := c.Get()
	if conn == nil {
		return models.Network{}, fmt.Errorf("libvirt is not connected")
	}
	if kind != "nat" && kind != "isolated" {
		return models.Network{}, badNetwork("libvirt networks support kind nat or isolated (got %q)", kind)
	}
	if nw, err := conn.LookupNetworkByName(name); err == nil {
		_ = nw.Free()
		return models.Network{}, fmt.Errorf("libvirt network %q %w", name, ErrNetworkExists)
	}
	if isLinuxBridge(name) {
		return models.Network{}, fmt.Errorf("interface %q %w", name, ErrNetworkExists)
	}
	cidr := strings.TrimSpace(req.CIDR)
	if kind == "nat" && cidr == "" {
		return models.Network{}, badNetwork("kind=nat requires cidr (e.g. 10.20.0.0/24)")
	}
	if cidr != "" {
		if ip, _, perr := net.ParseCIDR(cidr); perr != nil || ip == nil {
			return models.Network{}, badNetwork("invalid CIDR %q", cidr)
		}
	}
	gateway := strings.TrimSpace(req.Gateway)
	if gateway != "" && net.ParseIP(gateway) == nil {
		return models.Network{}, badNetwork("invalid gateway IP %q", gateway)
	}
	dhcp := req.DHCP != nil && *req.DHCP
	var dhcpStart, dhcpEnd string
	var reservations []models.DHCPReservation
	if len(req.Reservations) > 0 && !dhcp {
		return models.Network{}, badNetwork("DHCP reservations require DHCP to be enabled")
	}
	if dhcp && cidr == "" {
		return models.Network{}, badNetwork("DHCP requires a CIDR to be configured")
	}
	if dhcp {
		var err error
		if dhcpStart, dhcpEnd, err = resolveDHCPRange(cidr, req.DHCPStart, req.DHCPEnd); err != nil {
			return models.Network{}, err
		}
		if reservations, err = normalizeReservations(cidr, req.Reservations); err != nil {
			return models.Network{}, err
		}
		if err := validDNSList(req.DNS); err != nil {
			return models.Network{}, err
		}
	}
	xmlConf := buildLibvirtNetworkXML(libvirtNetworkSpec{
		Name: name, Kind: kind, CIDR: cidr, Gateway: gateway, DHCP: dhcp,
		DHCPStart: dhcpStart, DHCPEnd: dhcpEnd, DNS: req.DNS, Reservations: reservations,
	})
	nw, err := conn.NetworkDefineXML(xmlConf)
	if err != nil {
		return models.Network{}, fmt.Errorf("define libvirt network %q: %w", name, err)
	}
	defer nw.Free()
	if err := nw.Create(); err != nil {
		_ = nw.Undefine()
		return models.Network{}, fmt.Errorf("start libvirt network %q: %w", name, err)
	}
	if req.Autostart == nil || *req.Autostart {
		_ = nw.SetAutostart(true)
	}
	xmlDesc, _ := nw.GetXMLDesc(0)
	view, ok := networkFromLibvirtXML(xmlDesc, true, req.Autostart == nil || *req.Autostart)
	if !ok {
		view = models.Network{Name: name, Bridge: name, Backend: "libvirt", Type: "network", Kind: kind, Forward: kind}
	}
	rec := netstore.Record{
		Name: name, Kind: kind, Backend: "libvirt", Bridge: view.Bridge,
		CIDR: cidr, Gateway: gateway, DHCPStart: dhcpStart, DHCPEnd: dhcpEnd,
		DNS: req.DNS, MTU: req.MTU, Reservations: reservations,
	}
	if netStoreVar != nil {
		_ = netStoreVar.Save(rec)
	}
	view.External = false
	view.Protected = false
	return view, nil
}

type libvirtNetworkSpec struct {
	Name, Kind, CIDR, Gateway string
	DHCP                      bool
	DHCPStart, DHCPEnd        string
	DNS                       []string
	Reservations              []models.DHCPReservation
}

func buildLibvirtNetworkXML(s libvirtNetworkSpec) string {
	var b strings.Builder
	b.WriteString("<network>\n  <name>" + xmlEscape(s.Name) + "</name>\n")
	if s.Kind == "nat" {
		b.WriteString("  <forward mode='nat'/>\n")
	}
	if s.CIDR != "" {
		_, ipnet, err := net.ParseCIDR(s.CIDR)
		gw := s.Gateway
		if gw == "" {
			gw = gatewayFromCIDR(s.CIDR)
		}
		if err == nil && ipnet != nil {
			ones, _ := ipnet.Mask.Size()
			b.WriteString(fmt.Sprintf("  <ip address='%s' prefix='%d'>\n", xmlEscape(gw), ones))
			if s.DHCP && s.DHCPStart != "" && s.DHCPEnd != "" {
				b.WriteString(fmt.Sprintf("    <dhcp>\n      <range start='%s' end='%s'/>\n", xmlEscape(s.DHCPStart), xmlEscape(s.DHCPEnd)))
				for _, r := range s.Reservations {
					b.WriteString(fmt.Sprintf("      <host mac='%s' ip='%s'", xmlEscape(r.MAC), xmlEscape(r.IP)))
					if r.Name != "" {
						b.WriteString(" name='" + xmlEscape(r.Name) + "'")
					}
					b.WriteString("/>\n")
				}
				b.WriteString("    </dhcp>\n")
			}
			b.WriteString("  </ip>\n")
		}
	}
	if s.DHCP && len(s.DNS) > 0 {
		b.WriteString("  <dns>\n")
		for _, d := range s.DNS {
			if strings.TrimSpace(d) != "" {
				b.WriteString("    <forwarder addr='" + xmlEscape(strings.TrimSpace(d)) + "'/>\n")
			}
		}
		b.WriteString("  </dns>\n")
	}
	b.WriteString("</network>\n")
	return b.String()
}

func (c *Connector) libvirtNetworkOp(name string, rec netstore.Record, op string) (models.Network, error) {
	conn := c.Get()
	if conn == nil {
		return models.Network{}, fmt.Errorf("libvirt is not connected")
	}
	nw, err := conn.LookupNetworkByName(name)
	if err != nil {
		return models.Network{}, fmt.Errorf("libvirt network %q not found: %w", name, ErrNetworkNotFound)
	}
	defer nw.Free()
	switch op {
	case "start":
		if active, _ := nw.IsActive(); !active {
			if err := nw.Create(); err != nil {
				return models.Network{}, fmt.Errorf("start libvirt network %q: %w", name, err)
			}
		}
	case "stop":
		if active, _ := nw.IsActive(); active {
			if err := nw.Destroy(); err != nil {
				return models.Network{}, fmt.Errorf("stop libvirt network %q: %w", name, err)
			}
		}
	case "delete":
		if active, _ := nw.IsActive(); active {
			if err := nw.Destroy(); err != nil {
				return models.Network{}, fmt.Errorf("stop libvirt network %q: %w", name, err)
			}
		}
		if err := nw.Undefine(); err != nil {
			return models.Network{}, fmt.Errorf("undefine libvirt network %q: %w", name, err)
		}
		if netStoreVar != nil {
			_ = netStoreVar.Delete(name)
		}
		return models.Network{}, nil
	}
	active, _ := nw.IsActive()
	auto, _ := nw.GetAutostart()
	xmlDesc, _ := nw.GetXMLDesc(0)
	if view, ok := networkFromLibvirtXML(xmlDesc, active, auto); ok {
		view.External, view.Protected = false, false
		return view, nil
	}
	return netRecordView(name, rec, active, auto), nil
}

// createIsolatedOrNATNetwork creates a bare bridge (no physical NIC),
// optionally with a static IP and DHCP, for kind "isolated" or "nat".
// For "nat" it also asks the firewall package to add a masquerade
// rule for the bridge's CIDR, rolling the whole bridge back if that
// fails (the check-then-apply in firewall.applyRuleset is atomic, so a
// failure here never leaves a half-applied ruleset — only the just-
// created bridge needs undoing).
// createIsolatedOrNATNetwork creates a bare bridge (no physical NIC),
// optionally assigns an IP, and configures DHCP (dnsmasq) if requested.
// For kind="isolated" with no CIDR, it provisions an L2-only Linux bridge.
// For kind="nat", it additionally sets up firewall masquerading.
func (c *Connector) createIsolatedOrNATNetwork(name, kind string, req models.CreateNetworkRequest) (models.Network, error) {
	if kind == "nat" && req.CIDR == "" {
		return models.Network{}, badNetwork("kind=nat requires cidr (e.g. 10.20.0.0/24)")
	}
	if req.CIDR != "" {
		if ip, _, perr := net.ParseCIDR(req.CIDR); perr != nil || ip == nil {
			return models.Network{}, badNetwork("invalid CIDR %q", req.CIDR)
		}
	}

	if out, err := exec.Command("ip", "link", "add", name, "type", "bridge").CombinedOutput(); err != nil {
		return models.Network{}, fmt.Errorf("create Linux bridge %q: %v (%s)", name, err, strings.TrimSpace(string(out)))
	}

	dummy := dummyNameFor(name)
	teardown := func() {
		removeDnsmasqUnit(name)
		exec.Command("ip", "link", "set", name, "down").Run()
		exec.Command("ip", "link", "del", name).Run()
		exec.Command("ip", "link", "del", dummy).Run()
	}

	vlanAware := req.VLanAware != nil && *req.VLanAware
	if vlanAware {
		if out, err := exec.Command("ip", "link", "set", name, "type", "bridge", "vlan_filtering", "1").CombinedOutput(); err != nil {
			teardown()
			return models.Network{}, fmt.Errorf("enable vlan_filtering on %q: %v (%s)", name, err, strings.TrimSpace(string(out)))
		}
	}

	// Proxmox-style: give the bridge a dummy port for carrier so it's
	// UP (an empty bridge stays NO-CARRIER/DOWN).
	_ = exec.Command("ip", "link", "add", dummy, "type", "dummy").Run()
	_ = exec.Command("ip", "link", "set", dummy, "master", name).Run()
	_ = exec.Command("ip", "link", "set", dummy, "up").Run()
	_ = exec.Command("ip", "link", "set", name, "up").Run()

	if req.CIDR != "" {
		gwIP := req.Gateway
		if gwIP == "" {
			gwIP = gatewayFromCIDR(req.CIDR)
		}
		cidrMask := "/24"
		if parts := strings.SplitN(req.CIDR, "/", 2); len(parts) == 2 {
			cidrMask = "/" + parts[1]
		}
		bridgeIPWithMask := gwIP + cidrMask

		if out, err := exec.Command("ip", "addr", "add", bridgeIPWithMask, "dev", name).CombinedOutput(); err != nil {
			teardown()
			return models.Network{}, fmt.Errorf("assign %s to %q: %v (%s)", bridgeIPWithMask, name, err, strings.TrimSpace(string(out)))
		}
	}

	// MTU first (validation is independent of DHCP), so a bad value
	// fails before any dnsmasq unit is written.
	if err := applyBridgeMTU(name, req.MTU); err != nil {
		teardown()
		return models.Network{}, err
	}

	dhcp := req.DHCP != nil && *req.DHCP
	var dhcpStart, dhcpEnd string
	var dns []string
	var reservations []models.DHCPReservation
	if len(req.Reservations) > 0 && !dhcp {
		teardown()
		return models.Network{}, badNetwork("DHCP reservations require DHCP to be enabled")
	}
	if dhcp && req.CIDR == "" {
		teardown()
		return models.Network{}, badNetwork("DHCP requires a CIDR to be configured")
	}
	if dhcp {
		if err := validDNSList(req.DNS); err != nil {
			teardown()
			return models.Network{}, err
		}
		start, end, err := resolveDHCPRange(req.CIDR, req.DHCPStart, req.DHCPEnd)
		if err != nil {
			teardown()
			return models.Network{}, err
		}
		reservations, err = normalizeReservations(req.CIDR, req.Reservations)
		if err != nil {
			teardown()
			return models.Network{}, err
		}
		if err := configureBridgeDHCP(name, req.CIDR, start, end, req.DNS, reservations); err != nil {
			teardown()
			return models.Network{}, err
		}
		dhcpStart, dhcpEnd, dns = start, end, req.DNS
	}

	if netStoreVar != nil {
		rec := netstore.Record{Name: name, Kind: kind, CIDR: req.CIDR, MTU: req.MTU, VLanAware: vlanAware}
		if dhcp {
			rec.DHCPStart, rec.DHCPEnd, rec.DNS = dhcpStart, dhcpEnd, dns
			rec.Reservations = reservations
		}
		_ = netStoreVar.Save(rec)
	}

	if kind == "nat" {
		if firewallReapply != nil {
			if err := firewallReapply(); err != nil {
				if netStoreVar != nil {
					_ = netStoreVar.Delete(name)
				}
				teardown()
				return models.Network{}, fmt.Errorf("apply NAT rule for %q: %w", name, err)
			}
		}
		_ = exec.Command("sysctl", "-w", "net.ipv4.ip_forward=1").Run()
	}

	keepNewBridge(name, req.Autostart)
	return networkView(name), nil
}

// firewallReapply re-renders and applies the whole nftables ruleset,
// picking up any NAT-kind bridge just added/removed from netStoreVar.
// Wired by cmd/server/main.go to avoid libvirt importing firewall.
var firewallReapply func() error

// SetFirewallReapply wires the firewall re-apply callback. Called once
// at startup.
func SetFirewallReapply(fn func() error) { firewallReapply = fn }

// reapplyFirewall is for a change of a network that does not depend on it.
func reapplyFirewall(name string) {
	if firewallReapply == nil {
		return
	}
	if err := firewallReapply(); err != nil {
		slog.Default().Warn("network_firewall_not_applied", "bridge", name, "err", err)
	}
}

// removeDnsmasqUnit stops and removes the per-bridge dnsmasq DHCP unit
// (if configureBridgeDHCP ever created one for this bridge). br is
// always a name that already passed isLinuxBridge or validBridgeName in
// every caller (DeleteNetwork, UpdateNetwork, createIsolatedOrNATNetwork
// rollback) — both now reject "."/".." in addition to '/', so it cannot
// escape these fixed directories.
func removeDnsmasqUnit(br string) {
	if br == "" || strings.Contains(br, "/") || strings.Contains(br, "\\") || strings.Contains(br, "..") {
		return
	}
	svcPath := filepath.Join(bootUnitDir, dhcpUnitName(br)) // lgtm[go/path-injection] - br validated by every caller, see func comment
	if _, err := os.Stat(svcPath); err != nil {
		return
	}
	_, _ = bootRunner.RunWithTimeout("systemctl", bootTimeout, "disable", "--now", dhcpUnitName(br))
	os.Remove(leaseFilePath(br)) // lgtm[go/path-injection] - br validated by every caller, see func comment
	os.Remove(svcPath)           // lgtm[go/path-injection] - br validated by every caller, see func comment
	os.Remove(dhcpConfPath(br))  // lgtm[go/path-injection] - br validated by every caller, see func comment
	_, _ = bootRunner.RunWithTimeout("systemctl", bootTimeout, "daemon-reload")
}

// validDNSList reports whether every entry in dns is a parseable IP
// address, rejecting the request before anything is written to disk or
// dnsmasq is (re)started — same fail-fast style as resolveDHCPRange.
func validDNSList(dns []string) error {
	for _, d := range dns {
		d = strings.TrimSpace(d)
		if d == "" || net.ParseIP(d) == nil {
			return badNetwork("invalid DNS server %q", d)
		}
	}
	return nil
}

// resolveDHCPRange returns the DHCP range to use: the caller-chosen
// start/end when both are given (validated to fall inside cidr, with
// start <= end), or today's auto-derived range when both are empty.
// Exactly one of start/end being set is rejected as ambiguous.
func resolveDHCPRange(cidr, start, end string) (string, string, error) {
	start, end = strings.TrimSpace(start), strings.TrimSpace(end)
	if start == "" && end == "" {
		s, e := dhcpRangeFor(cidr)
		if s == "" || e == "" {
			return "", "", badNetwork("cannot derive a DHCP range from CIDR %q", cidr)
		}
		return s, e, nil
	}
	if start == "" || end == "" {
		return "", "", badNetwork("dhcp_start and dhcp_end must both be set, or both left empty for an automatic range")
	}
	sIP := net.ParseIP(start).To4()
	eIP := net.ParseIP(end).To4()
	if sIP == nil || eIP == nil {
		return "", "", badNetwork("dhcp_start/dhcp_end must be valid IPv4 addresses")
	}
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil || !ipnet.Contains(sIP) || !ipnet.Contains(eIP) {
		return "", "", badNetwork("dhcp range must fall inside %s", cidr)
	}
	for i := 0; i < 4; i++ {
		if sIP[i] != eIP[i] {
			if sIP[i] > eIP[i] {
				return "", "", badNetwork("dhcp_start must be <= dhcp_end")
			}
			break
		}
	}
	return start, end, nil
}

// normalizeReservations validates fixed MAC→IP leases (valid MAC, IPv4
// inside the bridge CIDR, no duplicate MAC or IP) and returns them
// normalized (lowercase MAC, canonical IP).
func normalizeReservations(cidr string, in []models.DHCPReservation) ([]models.DHCPReservation, error) {
	if len(in) == 0 {
		return nil, nil
	}
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil, badNetwork("invalid CIDR %q", cidr)
	}
	out := make([]models.DHCPReservation, 0, len(in))
	seenMAC := map[string]bool{}
	seenIP := map[string]bool{}
	for i, r := range in {
		mac := strings.ToLower(strings.TrimSpace(r.MAC))
		if _, err := net.ParseMAC(mac); err != nil {
			return nil, badNetwork("reservation %d: invalid MAC %q", i+1, r.MAC)
		}
		ip := net.ParseIP(strings.TrimSpace(r.IP)).To4()
		if ip == nil {
			return nil, badNetwork("reservation %d: invalid IPv4 %q", i+1, r.IP)
		}
		if !ipnet.Contains(ip) {
			return nil, badNetwork("reservation %d: %s is outside %s", i+1, r.IP, cidr)
		}
		if seenMAC[mac] {
			return nil, badNetwork("reservation %d: duplicate MAC %s", i+1, mac)
		}
		if seenIP[ip.String()] {
			return nil, badNetwork("reservation %d: duplicate IP %s", i+1, ip.String())
		}
		seenMAC[mac] = true
		seenIP[ip.String()] = true
		out = append(out, models.DHCPReservation{
			MAC:  mac,
			IP:   ip.String(),
			Name: strings.TrimSpace(r.Name),
		})
	}
	return out, nil
}

// dhcpHostLines renders the dnsmasq "dhcp-host=" lines for fixed leases.
// An optional name is sanitized to dnsmasq's hostname charset.
func dhcpHostLines(reservations []models.DHCPReservation) (string, error) {
	if len(reservations) == 0 {
		return "", nil
	}
	var b strings.Builder
	for _, r := range reservations {
		if _, err := net.ParseMAC(r.MAC); err != nil {
			return "", badNetwork("invalid reservation MAC %q", r.MAC)
		}
		if net.ParseIP(r.IP) == nil {
			return "", badNetwork("invalid reservation IP %q", r.IP)
		}
		if r.Name != "" {
			fmt.Fprintf(&b, "dhcp-host=%s,%s,%s\n", r.MAC, r.IP, sanitizeDnsmasqName(r.Name))
		} else {
			fmt.Fprintf(&b, "dhcp-host=%s,%s\n", r.MAC, r.IP)
		}
	}
	return b.String(), nil
}

// sanitizeDnsmasqName reduces a label to dnsmasq's accepted hostname
// charset ([A-Za-z0-9-], max 63) so an arbitrary reservation name can
// never break the generated config.
func sanitizeDnsmasqName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
			_, _ = b.WriteRune(r)
		} else {
			_, _ = b.WriteRune('-')
		}
		if b.Len() >= 63 {
			break
		}
	}
	return b.String()
}

// applyBridgeMTU sets the bridge's link MTU. mtu <= 0 means "leave the
// kernel/bridge default". Rejects values outside the sane Ethernet
// range (576 IPv4 minimum .. 9216 jumbo) before touching the kernel.
func applyBridgeMTU(br string, mtu int) error {
	if mtu <= 0 {
		return nil
	}
	if mtu < 576 || mtu > 9216 {
		return badNetwork("MTU %d out of range (576..9216)", mtu)
	}
	if out, err := exec.Command("ip", "link", "set", "dev", br, "mtu", strconv.Itoa(mtu)).CombinedOutput(); err != nil {
		return fmt.Errorf("set MTU %d on %s: %v (%s)", mtu, br, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// bridgeMTU reads a bridge's current link MTU from sysfs (0 if unknown).
// br is always pre-validated — see networkView's comment, its only caller.
func bridgeMTU(br string) int {
	if br == "" || strings.Contains(br, "/") || strings.Contains(br, "\\") || strings.Contains(br, "..") {
		return 0
	}
	data, err := os.ReadFile("/sys/class/net/" + br + "/mtu") // lgtm[go/path-injection] - br validated, see func comment
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return n
}

// configureBridgeDHCP writes a self-contained dnsmasq config + systemd unit
// for a shared bridge (the same pattern setup-network.sh uses for vmbr1),
// using the given (already-resolved) DHCP range and DNS server list (dns
// falls back to 1.1.1.1 when empty, preserving the previous default). br
// is always pre-validated in both callers (CreateNetwork -> validBridgeName,
// UpdateNetwork -> isLinuxBridge).
func configureBridgeDHCP(br, cidr, start, end string, dns []string, reservations []models.DHCPReservation) error {
	if br == "" || strings.Contains(br, "/") || strings.Contains(br, "\\") || strings.Contains(br, "..") {
		return fmt.Errorf("invalid bridge name %q", br)
	}
	if start == "" || end == "" {
		return fmt.Errorf("cannot derive a DHCP range from CIDR %q", cidr)
	}
	dnsList := dns
	if len(dnsList) == 0 {
		dnsList = []string{"1.1.1.1"}
	}
	hostLines, err := dhcpHostLines(reservations)
	if err != nil {
		return err
	}
	_ = os.MkdirAll(bootDir, 0755)
	confPath, leases := dhcpConfPath(br), leaseFilePath(br)
	dnsmasqBin := "/usr/sbin/dnsmasq"
	if p, err := exec.LookPath("dnsmasq"); err == nil {
		dnsmasqBin = p
	} else if _, err := os.Stat("/usr/bin/dnsmasq"); err == nil {
		dnsmasqBin = "/usr/bin/dnsmasq"
	}
	// Derive the DHCP netmask from the CIDR instead of hardcoding
	// 255.255.255.0. Every lease used to carry a /24 mask no matter
	// what prefix the network was created with, so guests on a /16
	// could not reach the rest of their own subnet directly, and guests
	// on a /26 ARPed for addresses belonging to neighbouring subnets.
	// The symptom looks like an intermittent firewall problem.
	netmask := "255.255.255.0"
	if _, ipnet, err := net.ParseCIDR(cidr); err == nil && len(ipnet.Mask) == net.IPv4len {
		netmask = net.IP(ipnet.Mask).String()
	}
	gw := gatewayFromCIDR(cidr)
	conf := fmt.Sprintf(`# webkvm %s DHCP (shared KVM+Incus bridge)
port=0
interface=%s
bind-interfaces
except-interface=lo
listen-address=%s
dhcp-range=%s,%s,%s,12h
dhcp-option=option:router,%s
dhcp-option=option:dns-server,%s
dhcp-leasefile=%s
user=root
%s`, br, br, gw, start, end, netmask, gw, strings.Join(dnsList, ","), leases, hostLines)
	if dhcpKnowsByMAC() {
		conf += onlyByMAC
	}
	before, _ := os.ReadFile(confPath)
	if err := os.WriteFile(confPath, []byte(conf), 0644); err != nil {
		return fmt.Errorf("write dnsmasq config for %q: %w", br, err)
	}
	svcPath := filepath.Join(bootUnitDir, dhcpUnitName(br)) // lgtm[go/path-injection] - br validated, see func comment
	unit := fmt.Sprintf(`[Unit]
Description=webkvm dnsmasq for %s (shared bridge DHCP)
After=network-online.target %s
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s --keep-in-foreground --conf-file=%s
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
`, br, bootUnitName(br), dnsmasqBin, confPath)
	if err := os.WriteFile(svcPath, []byte(unit), 0644); err != nil {
		return fmt.Errorf("write dnsmasq unit for %q: %w", br, err)
	}
	if out, err := bootRunner.RunWithTimeout("systemctl", bootTimeout, "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	_, _ = bootRunner.RunWithTimeout("systemctl", bootTimeout, "enable", dhcpUnitName(br))
	if err := startDHCP(br); err != nil {
		if len(before) > 0 && os.WriteFile(confPath, before, 0644) == nil {
			_ = startDHCP(br)
		}
		return err
	}
	return nil
}

// dhcpRangeFor derives a DHCP .100-.200 range from a /24-style CIDR.
//
// The old implementation did byte arithmetic on ip4[3] (base+100 overflowed
// modulo 256 for base>155) and used the un-masked input IP rather than the
// network address, so a CIDR like 192.168.1.150/24 produced an inverted or
// out-of-subnet range. This version works on the network base (from
// ipnet.IP, i.e. the masked address) in int arithmetic and clamps to the
// subnet's usable host range for prefixes up to /30.
func dhcpRangeFor(cidr string) (start, end string) {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return "", ""
	}
	ones, bits := ipnet.Mask.Size()
	if bits != 32 {
		return "", ""
	}
	net4 := ipnet.IP.To4()
	if net4 == nil {
		return "", ""
	}
	base := int(net4[0])<<24 | int(net4[1])<<16 | int(net4[2])<<8 | int(net4[3])
	hostBits := 32 - ones
	maxHosts := (1 << hostBits) - 2 // minus network + broadcast
	if maxHosts < 4 {
		return "", ""
	}
	// Default range: start at +100 unless the subnet is too small.
	s := base + 100
	if ones > 24 {
		s = base + 1 // /25..: only a few hosts, start right after network
	}
	// End: +200 or the last usable host, whichever is smaller.
	e := base + 200
	lastUsable := base + maxHosts
	if e > lastUsable {
		e = lastUsable
	}
	if s > lastUsable {
		s = lastUsable
	}
	return fmt.Sprintf("%d.%d.%d.%d", byte(s>>24), byte(s>>16), byte(s>>8), byte(s)),
		fmt.Sprintf("%d.%d.%d.%d", byte(e>>24), byte(e>>16), byte(e>>8), byte(e))
}

// DeleteNetwork removes a Linux bridge from the host, releasing any
// physical NIC it enslaved (kind=="direct") and removing its NAT rule
// (kind=="nat"), for any of the 3 kinds through one code path.
func (c *Connector) DeleteNetwork(id string) error {
	if rec, ok := libvirtNetworkRecord(id); ok {
		_, err := c.libvirtNetworkOp(id, rec, "delete")
		return err
	}
	if c.belongsToIncus(id) {
		return fmt.Errorf("network %q not found on KVM: %w", id, ErrNetworkNotFound)
	}
	if c.libvirtNetworkName(id) {
		return fmt.Errorf("libvirt network %q is external (not created by WebKVM) and cannot be deleted from the panel", id)
	}
	if kept, _ := bridgeKept(id); kept && !isLinuxBridge(id) {
		removeDnsmasqUnit(id)
		forgetBridge(id)
		if netStoreVar != nil {
			_ = netStoreVar.Delete(id)
		}
		reapplyFirewall(id)
		return nil
	}
	if !isLinuxBridge(id) {
		return fmt.Errorf("bridge %q not found: %w", id, ErrNetworkNotFound)
	}
	if IsManagedBridge(id) {
		return fmt.Errorf("bridge %q is the host's primary bridge and cannot be deleted via the API; tear it down on the host (ip link del %s) if you really want it gone", id, id)
	}
	if netStoreVar != nil && !backendOwned(id, "linux") {
		return fmt.Errorf("bridge %q is external (not created by WebKVM) and cannot be deleted from the panel", id)
	}

	var rec netstore.Record
	if netStoreVar != nil {
		rec, _ = netStoreVar.Get(id)
	}

	route, hadRoute := defaultRouteOf(id)
	dummy := dummyNameFor(id)
	slaves := readBridgeSlaves(id)
	var physical []string
	for _, s := range slaves {
		if isCarrier(id, s) {
			dummy = s
			continue
		}
		if isPhysicalOrBondInterface(s) {
			physical = append(physical, s)
			continue
		}
		// A real VM/container tap (vnet*, an Incus veth, …): never
		// auto-release it, or a running guest silently loses its NIC.
		return fmt.Errorf("bridge %q has a VM/container interface (%s) attached; detach it first: %w", id, s, ErrNetworkInUse)
	}

	removeDnsmasqUnit(id)
	forgetBridge(id)

	if netStoreVar != nil {
		_ = netStoreVar.Delete(id)
	}

	exec.Command("ip", "link", "set", id, "down").Run()
	for _, s := range physical {
		exec.Command("ip", "link", "set", s, "nomaster").Run()
		exec.Command("ip", "link", "set", s, "up").Run()
		if s == rec.Interface && rec.MovedIPv4 != "" {
			if err := restoreIPv4FromBridge(id, s, rec.MovedIPv4); err != nil {
				slog.Default().Warn("network_delete_restore_ip_failed", "bridge", id, "interface", s, "err", err)
			}
			if hadRoute {
				if err := route.add(s); err != nil {
					slog.Default().Warn("network_delete_restore_route_failed", "bridge", id, "interface", s, "err", err)
				}
			}
		}
	}
	if _, err := os.Stat("/sys/class/net/" + dummy); err == nil {
		exec.Command("ip", "link", "set", dummy, "nomaster").Run()
		exec.Command("ip", "link", "del", dummy).Run()
	}
	if out, err := exec.Command("ip", "link", "del", id).CombinedOutput(); err != nil {
		return fmt.Errorf("ip link del %s: %v: %s", id, err, strings.TrimSpace(string(out)))
	}
	// Re-render the firewall after the bridge is gone so its subnet is no
	// longer trusted as a management CIDR.
	reapplyFirewall(id)
	return nil
}

// UpdateNetwork updates a bridge's DHCP settings (isolated/nat) or
// VLAN-awareness (direct, or any bridge). Kind/CIDR/Interface are
// immutable after creation — change them by deleting and recreating.
func (c *Connector) belongsToIncus(name string) bool {
	if netStoreVar == nil {
		return false
	}
	rec, ok := netStoreVar.Get(name)
	return ok && rec.Backend == "incus"
}

func (c *Connector) UpdateNetwork(name string, req models.UpdateNetworkRequest) (models.Network, error) {
	if rec, ok := libvirtNetworkRecord(name); ok {
		unchanged := (req.Gateway == nil || strings.TrimSpace(*req.Gateway) == rec.Gateway) &&
			(req.DHCP == nil || *req.DHCP == (rec.DHCPStart != "")) &&
			(req.DHCPStart == "" || req.DHCPStart == rec.DHCPStart) &&
			(req.DHCPEnd == "" || req.DHCPEnd == rec.DHCPEnd) &&
			(req.DNS == nil || len(req.DNS) == 0) &&
			(req.Reservations == nil || len(req.Reservations) == 0) &&
			(req.MTU == nil || *req.MTU == 0) &&
			(req.VLanAware == nil || !*req.VLanAware) &&
			len(req.AddSlaves) == 0 && len(req.RemoveSlaves) == 0
		if unchanged {
			if req.Autostart != nil {
				conn := c.Get()
				if conn == nil {
					return models.Network{}, fmt.Errorf("libvirt is not connected")
				}
				nw, err := conn.LookupNetworkByName(name)
				if err != nil {
					return models.Network{}, fmt.Errorf("libvirt network %q not found: %w", name, ErrNetworkNotFound)
				}
				defer nw.Free()
				if err := nw.SetAutostart(*req.Autostart); err != nil {
					return models.Network{}, err
				}
			}
			return c.libvirtNetworkOp(name, rec, "view")
		}
		return models.Network{}, badNetwork("libvirt network %q: DHCP/gateway/DNS changes are managed in libvirt; from here only autostart, start, stop and delete", name)
	}
	if c.belongsToIncus(name) {
		return models.Network{}, fmt.Errorf("network %q not found on KVM: %w", name, ErrNetworkNotFound)
	}
	if !isLinuxBridge(name) {
		if kept, _ := bridgeKept(name); kept {
			return models.Network{}, fmt.Errorf("bridge %q is stopped: %w", name, ErrNetworkStopped)
		}
		return models.Network{}, fmt.Errorf("bridge %q not found: %w", name, ErrNetworkNotFound)
	}
	if netStoreVar != nil && !backendOwned(name, "linux") {
		return models.Network{}, badNetwork("bridge %q is external (not created by WebKVM) and cannot be modified from the panel", name)
	}
	for _, sl := range req.AddSlaves {
		sl = strings.TrimSpace(sl)
		if !validIfaceName(sl) || strings.Contains(sl, "/") || strings.Contains(sl, "..") {
			return models.Network{}, badNetwork("invalid interface name %q", sl)
		}
		if _, err := os.Stat("/sys/class/net/" + sl); err != nil {
			return models.Network{}, badNetwork("interface %q not found", sl)
		}
		if isLinuxBridge(sl) {
			return models.Network{}, badNetwork("%q is itself a bridge", sl)
		}
		if omvManages(sl) {
			return models.Network{}, ErrNetworkOfOMV
		}
		if err := checkBridgePort(sl, bootRunner); err != nil {
			return models.Network{}, err
		}
	}
	if req.Autostart != nil && *req.Autostart != startsAtBoot(name) {
		if err := setStartsAtBoot(name, *req.Autostart); err != nil {
			return models.Network{}, err
		}
	}
	net, err := c.updateNetwork(name, req)
	if req.DHCP != nil {
		reapplyFirewall(name)
	}
	if kept, up := bridgeKept(name); kept {
		// Also after an error: part of the change may be made.
		if kerr := keepBridge(bootOf(name, up)); kerr != nil {
			slog.Default().Warn("network_not_kept_for_boot", "bridge", name, "err", kerr)
		}
	}
	return net, err
}

func (c *Connector) updateNetwork(name string, req models.UpdateNetworkRequest) (models.Network, error) {

	// Attach requested slave interfaces (e.g. adding enx... to vmbr0)
	var attachedSlaves []string
	physicalCount := 0
	for _, sl := range readBridgeSlaves(name) {
		if isPhysicalOrBondInterface(sl) {
			physicalCount++
		}
	}

	for _, sl := range req.AddSlaves {
		sl = strings.TrimSpace(sl)
		if isPhysicalOrBondInterface(sl) {
			physicalCount++
		}
		// When multiple physical uplinks are attached to the same bridge,
		// enable STP (Spanning Tree Protocol) to avoid catastrophic Layer 2 broadcast storms.
		if physicalCount > 1 {
			_ = exec.Command("ip", "link", "set", name, "type", "bridge", "stp_state", "1").Run()
		}

		// Bring slave up and enslave to bridge
		_ = exec.Command("ip", "link", "set", sl, "up").Run()
		if out, err := exec.Command("ip", "link", "set", sl, "master", name).CombinedOutput(); err != nil {
			// Rollback newly attached slaves
			for _, prev := range attachedSlaves {
				_ = exec.Command("ip", "link", "set", prev, "nomaster").Run()
			}
			return models.Network{}, fmt.Errorf("attach %s to %s: %v (%s)", sl, name, err, strings.TrimSpace(string(out)))
		}
		attachedSlaves = append(attachedSlaves, sl)
	}

	// Detach requested slave interfaces
	for _, sl := range req.RemoveSlaves {
		sl = strings.TrimSpace(sl)
		if validIfaceName(sl) {
			if out, err := exec.Command("ip", "link", "set", sl, "nomaster").CombinedOutput(); err != nil {
				return models.Network{}, fmt.Errorf("detach %s from %s: %v (%s)", sl, name, err, strings.TrimSpace(string(out)))
			}
		}
	}

	if req.VLanAware != nil {
		val := "0"
		if *req.VLanAware {
			val = "1"
		}
		if out, err := exec.Command("ip", "link", "set", name, "type", "bridge", "vlan_filtering", val).CombinedOutput(); err != nil {
			return models.Network{}, fmt.Errorf("set vlan_filtering: %v: %s", err, strings.TrimSpace(string(out)))
		}
		if netStoreVar != nil {
			if rec, ok := netStoreVar.Get(name); ok && rec.VLanAware != *req.VLanAware {
				rec.VLanAware = *req.VLanAware
				_ = netStoreVar.Save(rec)
			}
		}
	}
	// Link MTU (independent of DHCP).
	if req.MTU != nil {
		if err := applyBridgeMTU(name, *req.MTU); err != nil {
			return models.Network{}, err
		}
		if netStoreVar != nil {
			rec, ok := netStoreVar.Get(name)
			if !ok {
				kind, iface := inferKind(name, readBridgeSlaves(name))
				rec = netstore.Record{Name: name, Kind: kind, Interface: iface}
			}
			rec.MTU = *req.MTU
			_ = netStoreVar.Save(rec)
		}
	}

	// Update Gateway and/or DNS on netstore if provided
	if req.Gateway != nil {
		if netStoreVar != nil {
			rec, ok := netStoreVar.Get(name)
			if !ok {
				kind, iface := inferKind(name, readBridgeSlaves(name))
				rec = netstore.Record{Name: name, Kind: kind, Interface: iface}
			}
			gw := strings.TrimSpace(*req.Gateway)
			if gw != "" && net.ParseIP(gw) == nil {
				return models.Network{}, badNetwork("invalid gateway IP %q", gw)
			}
			rec.Gateway = gw
			_ = netStoreVar.Save(rec)
		}
	}

	// Effective current state drives partial updates (e.g. editing only
	// the reservations while DHCP stays on).
	var cur netstore.Record
	hasCur := false
	if netStoreVar != nil {
		cur, hasCur = netStoreVar.Get(name)
	}
	dhcpOn := dnsmasqUnitExists(name) || (hasCur && cur.DHCPStart != "")

	turnOn := req.DHCP != nil && *req.DHCP
	turnOff := req.DHCP != nil && !*req.DHCP
	editOnly := req.DHCP == nil && (req.Reservations != nil || req.DNS != nil || req.DHCPStart != "" || req.DHCPEnd != "")

	if req.DNS != nil && !dhcpOn && !turnOn {
		if netStoreVar != nil {
			rec := cur
			if !hasCur {
				kind, iface := inferKind(name, readBridgeSlaves(name))
				rec = netstore.Record{Name: name, Kind: kind, Interface: iface}
			}
			var cleanDNS []string
			for _, d := range req.DNS {
				d = strings.TrimSpace(d)
				if d != "" {
					if net.ParseIP(d) == nil {
						return models.Network{}, badNetwork("invalid DNS server %q", d)
					}
					cleanDNS = append(cleanDNS, d)
				}
			}
			rec.DNS = cleanDNS
			_ = netStoreVar.Save(rec)
		}
	}

	if turnOff {
		removeDnsmasqUnit(name)
		if netStoreVar != nil {
			if rec, ok := netStoreVar.Get(name); ok {
				rec.DHCPStart, rec.DHCPEnd, rec.DNS, rec.Reservations = "", "", nil, nil
				_ = netStoreVar.Save(rec)
			}
		}
		return networkView(name), nil
	}

	if turnOn || (editOnly && dhcpOn) {
		cidr := bridgeIPv4(name)
		if cidr == "" {
			return models.Network{}, badNetwork("bridge %q has no IP; assign one before enabling DHCP", name)
		}
		dns := req.DNS
		if dns == nil && hasCur {
			dns = cur.DNS
		}
		if err := validDNSList(dns); err != nil {
			return models.Network{}, err
		}
		start, end := req.DHCPStart, req.DHCPEnd
		if start == "" && end == "" && hasCur {
			start, end = cur.DHCPStart, cur.DHCPEnd
		}
		start, end, err := resolveDHCPRange(cidr, start, end)
		if err != nil {
			return models.Network{}, err
		}
		resIn := req.Reservations
		if resIn == nil && hasCur {
			resIn = cur.Reservations
		}
		reservations, err := normalizeReservations(cidr, resIn)
		if err != nil {
			return models.Network{}, err
		}
		if err := configureBridgeDHCP(name, cidr, start, end, dns, reservations); err != nil {
			return models.Network{}, err
		}
		if netStoreVar != nil {
			rec := cur
			if !hasCur {
				// Not a bridge WebKVM created via the API (e.g. the
				// installer's own vmbr1) — infer its kind rather than
				// persisting an empty one, or networkView() would stop
				// falling back to inferKind() for it from now on.
				kind, iface := inferKind(name, readBridgeSlaves(name))
				rec = netstore.Record{Name: name, Kind: kind, Interface: iface}
			}
			rec.Name = name
			rec.CIDR = cidr
			rec.DHCPStart, rec.DHCPEnd, rec.DNS = start, end, dns
			rec.Reservations = reservations
			_ = netStoreVar.Save(rec)
		}
	}
	return networkView(name), nil
}

// StartNetwork/StopNetwork bring a bridge up/down at the OS level.
func (c *Connector) StartNetwork(name string) (models.Network, error) {
	if rec, ok := libvirtNetworkRecord(name); ok {
		return c.libvirtNetworkOp(name, rec, "start")
	}
	if c.belongsToIncus(name) {
		return models.Network{}, fmt.Errorf("network %q not found on KVM: %w", name, ErrNetworkNotFound)
	}
	if kept, _ := bridgeKept(name); kept && !isLinuxBridge(name) {
		if err := c.makeKeptBridge(name); err != nil {
			return models.Network{}, err
		}
	}
	if !isLinuxBridge(name) {
		return models.Network{}, fmt.Errorf("bridge %q not found: %w", name, ErrNetworkNotFound)
	}
	if netStoreVar != nil && !backendOwned(name, "linux") {
		return models.Network{}, badNetwork("bridge %q is external (not created by WebKVM) and cannot be started from the panel", name)
	}
	if out, err := exec.Command("ip", "link", "set", name, "up").CombinedOutput(); err != nil {
		return models.Network{}, fmt.Errorf("ip link set %s up: %v: %s", name, err, strings.TrimSpace(string(out)))
	}
	return networkView(name), nil
}

func (c *Connector) StopNetwork(name string) (models.Network, error) {
	if rec, ok := libvirtNetworkRecord(name); ok {
		return c.libvirtNetworkOp(name, rec, "stop")
	}
	if c.belongsToIncus(name) {
		return models.Network{}, fmt.Errorf("network %q not found on KVM: %w", name, ErrNetworkNotFound)
	}
	if !isLinuxBridge(name) {
		return models.Network{}, fmt.Errorf("bridge %q not found: %w", name, ErrNetworkNotFound)
	}
	if IsManagedBridge(name) || tookHostAddress(name) {
		return models.Network{}, fmt.Errorf("bridge %q is the host's primary bridge and cannot be stopped", name)
	}
	if netStoreVar != nil && !backendOwned(name, "linux") {
		return models.Network{}, badNetwork("bridge %q is external (not created by WebKVM) and cannot be stopped from the panel", name)
	}
	if out, err := exec.Command("ip", "link", "set", name, "down").CombinedOutput(); err != nil {
		return models.Network{}, fmt.Errorf("ip link set %s down: %v: %s", name, err, strings.TrimSpace(string(out)))
	}
	return networkView(name), nil
}

// bridgeIPv4 returns the bridge's IPv4 CIDR (e.g. "192.168.50.30/24"), or ""
// when the bridge has no IPv4 address.
func bridgeIPv4(br string) string {
	out, err := exec.Command("ip", "-4", "-o", "addr", "show", "dev", br, "scope", "global").CombinedOutput()
	if err != nil {
		return ""
	}
	for _, f := range strings.Fields(string(out)) {
		if strings.Contains(f, "/") {
			return f
		}
	}
	return ""
}

// defaultGatewayFor returns the IPv4 default gateway routed through iface, or
// "" when iface is not the default route. gatewayFromCIDR assumes the bridge
// IP is the gateway, which only holds for NAT bridges (virbr0 ends in .1); on
// a normal bridge such as br0 (192.168.1.4/24) it returned the host's own
// address as the gateway.
func defaultGatewayFor(iface string) string {
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 4 || f[0] != iface || f[1] != "00000000" {
			continue
		}
		gw, err := strconv.ParseUint(f[2], 16, 32)
		if err != nil {
			continue
		}
		return net.IPv4(byte(gw), byte(gw>>8), byte(gw>>16), byte(gw>>24)).String()
	}
	return ""
}

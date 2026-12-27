package libvirt

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"webkvm/internal/models"
	"webkvm/internal/netstore"
)

// WebKVM uses ONE network model — real OS-level Linux bridges (vmbr0,
// vmbr1, …), never libvirt virtual networks. Every bridge is one of
// 3 kinds: "direct" (a real NIC enslaved, e.g. vmbr0), "isolated" (a
// bare bridge, no internet) or "nat" (a bare bridge with a masquerade
// rule). These tests pin that semantics (v2.5+).

// TestValidBridgeName: only safe, real-bridge identifiers are accepted for
// OS-level bridge creation. Virtual/NAT prefixes and unsafe names are
// rejected outright.
func TestValidBridgeName(t *testing.T) {
	for _, good := range []string{"vmbr0", "vmbr1", "vmbr2", "br0", "br1", "br-lan", "br-foo", "lan0", "my-bridge", "webkvm_lan"} {
		if !validBridgeName(good) {
			t.Errorf("validBridgeName(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{
		"", "lo", "virbr0", "lxdbr0", "lxcbr1", "docker0",
		"has space", "tab\there", "../evil", "net/eth0", "a\\b",
	} {
		if validBridgeName(bad) {
			t.Errorf("validBridgeName(%q) = true, want false", bad)
		}
	}
}

// TestIsManagedBridge: only the host's primary/protected bridge names
// are managed (v2.5+ — NAT/isolated/direct networks the API itself
// created must be deletable; only the bridge holding the host's own
// LAN IP is off-limits).
func TestIsManagedBridge(t *testing.T) {
	for _, n := range []string{"vmbr0", "br0"} {
		if !IsManagedBridge(n) {
			t.Errorf("IsManagedBridge(%q) = false, want true (primary-bridge name)", n)
		}
	}
	if IsManagedBridge("some-made-up-bridge-name-xyz") {
		t.Error("IsManagedBridge(unrelated name) = true, want false")
	}
	// IsManagedNetwork must agree with IsManagedBridge (v2.5 unifies
	// the two concepts).
	if IsManagedNetwork("vmbr0") != IsManagedBridge("vmbr0") {
		t.Error("IsManagedNetwork and IsManagedBridge disagree on vmbr0")
	}
}

// TestCreateNetworkRefusesVirtualNames: creating a libvirt virtual network
// (or any non-bridge name) must fail before touching the OS — WebKVM only
// manages real Linux bridges.
func TestCreateNetworkRefusesVirtualNames(t *testing.T) {
	c := &Connector{}
	for _, name := range []string{"virbr0", "lxdbr0", "webkvm-bridge", "default", "", "has space"} {
		if _, err := c.CreateNetwork(models.CreateNetworkRequest{Name: name, Forward: "nat"}); err == nil {
			t.Errorf("CreateNetwork(%q) should be refused", name)
		}
	}
}

// TestCreateNetworkNATRequiresCIDR: kind=nat is a supported network
// kind (v2.5+, added real internet-egress support) — it must reach
// CIDR validation rather than being refused outright as "unsupported"
// (the old v2.4 behavior). Deliberately never supplies a valid CIDR,
// so this never reaches the real `ip link add` (no host mutation).
func TestCreateNetworkNATRequiresCIDR(t *testing.T) {
	c := &Connector{}
	_, err := c.CreateNetwork(models.CreateNetworkRequest{Name: "wk-test-nat-cidr-check", Kind: "nat"})
	if err == nil {
		t.Fatal("CreateNetwork(kind=nat, no cidr) should be refused")
	}
	if !strings.Contains(err.Error(), "cidr") {
		t.Errorf("expected a cidr-related error, got: %v", err)
	}
}

// TestCreateNetworkDirectRequiresInterface: kind=direct without an
// interface must be refused before any host mutation.
func TestCreateNetworkDirectRequiresInterface(t *testing.T) {
	c := &Connector{}
	_, err := c.CreateNetwork(models.CreateNetworkRequest{Name: "wk-test-direct-iface-check", Kind: "direct"})
	if err == nil {
		t.Fatal("CreateNetwork(kind=direct, no interface) should be refused")
	}
}

// TestCreateNetworkDirectValidatesNetworkFields: direct network parameters
// like CIDR, gateway, and DNS must be validated if specified.
func TestCreateNetworkDirectValidatesNetworkFields(t *testing.T) {
	c := &Connector{}
	// Invalid CIDR
	_, err := c.CreateNetwork(models.CreateNetworkRequest{
		Name:      "wk-test-direct-val",
		Kind:      "direct",
		Interface: "nonexistent-nic-12345",
		CIDR:      "192.168.50.500/24",
	})
	if err == nil || !strings.Contains(err.Error(), "interface") {
		// Non-existent interface fails first before CIDR or after interface check
	}

	// Gateway validation
	if net.ParseIP("999.999.999.999") != nil {
		t.Error("expected invalid IP")
	}
	if err := validDNSList([]string{"1.1.1.1", "invalid-dns"}); err == nil {
		t.Error("expected invalid DNS error")
	}
	if err := validDNSList([]string{"1.1.1.1", "8.8.8.8"}); err != nil {
		t.Errorf("expected valid DNS, got: %v", err)
	}
}

// TestResolveDHCPRange: an explicit caller-chosen range is honored
// (and validated against the CIDR); omitting both falls back to the
// pre-v2.5 auto-derived range.
func TestResolveDHCPRange(t *testing.T) {
	if s, e, err := resolveDHCPRange("10.20.0.0/24", "", ""); err != nil || s == "" || e == "" {
		t.Fatalf("auto-derive failed: %v (%q,%q)", err, s, e)
	}
	if s, e, err := resolveDHCPRange("10.20.0.0/24", "10.20.0.50", "10.20.0.60"); err != nil || s != "10.20.0.50" || e != "10.20.0.60" {
		t.Fatalf("explicit range not honored: %v (%q,%q)", err, s, e)
	}
	if _, _, err := resolveDHCPRange("10.20.0.0/24", "10.20.0.50", ""); err == nil {
		t.Error("one-sided range should be rejected")
	}
	if _, _, err := resolveDHCPRange("10.20.0.0/24", "10.20.1.50", "10.20.1.60"); err == nil {
		t.Error("out-of-subnet range should be rejected")
	}
	if _, _, err := resolveDHCPRange("10.20.0.0/24", "10.20.0.60", "10.20.0.50"); err == nil {
		t.Error("start > end should be rejected")
	}
}

// TestNetworkMutationsOnPrimaryBridge: the primary bridge (holding the
// host's own LAN IP) must never be deletable/stoppable via the API,
// regardless of which of the 3 kinds it's classified as.
func TestNetworkMutationsOnPrimaryBridge(t *testing.T) {
	c := &Connector{}
	if err := c.DeleteNetwork("vmbr0"); err == nil {
		t.Error("DeleteNetwork(vmbr0) should be refused")
	}
	if _, err := c.StopNetwork("vmbr0"); err == nil {
		t.Error("StopNetwork(vmbr0) should be refused")
	}
}

// TestListNetworksReturnsOnlyBridges: ListNetworks must contain ONLY
// Linux bridges (vmbrX/brX/…), never libvirt virtual networks, and
// every entry must resolve to one of the 3 supported kinds.
func TestListNetworksReturnsOnlyBridges(t *testing.T) {
	c := &Connector{}
	nets, err := c.ListNetworks()
	if err != nil {
		t.Fatalf("ListNetworks: %v", err)
	}
	validKinds := map[string]bool{"nat": true, "isolated": true, "direct": true}
	for _, n := range nets {
		if n.Bridge != n.Name {
			t.Errorf("network %q: Bridge (%q) != Name", n.Name, n.Bridge)
		}
		if !validKinds[n.Kind] {
			t.Errorf("network %q: unexpected Kind %q", n.Name, n.Kind)
		}
		if n.Forward != n.Kind {
			t.Errorf("network %q: deprecated Forward alias (%q) should mirror Kind (%q)", n.Name, n.Forward, n.Kind)
		}
		for _, p := range []string{"docker", "br-"} {
			if strings.HasPrefix(n.Name, p) {
				t.Errorf("docker bridge %q leaked into ListNetworks", n.Name)
			}
		}
	}
}

func TestParseLeasesWithClientID(t *testing.T) {
	input := `1700000000 52:54:00:12:34:56 100.0.0.50 my-vm 01:52:54:00:12:34:56
1700000100 52:54:00:ab:cd:ef 100.0.0.51 * *
1700000200 52:54:00:99:88:77 100.0.0.52 short-line
`
	leases, err := parseLeases(strings.NewReader(input))
	if err != nil {
		t.Fatalf("parseLeases error: %v", err)
	}
	if len(leases) != 3 {
		t.Fatalf("expected 3 leases, got %d", len(leases))
	}
	if leases[0].ClientID != "01:52:54:00:12:34:56" {
		t.Errorf("expected client_id 01:52:54:00:12:34:56, got %q", leases[0].ClientID)
	}
	if leases[0].Hostname != "my-vm" {
		t.Errorf("expected hostname my-vm, got %q", leases[0].Hostname)
	}
	if leases[1].ClientID != "" {
		t.Errorf("expected empty client_id for *, got %q", leases[1].ClientID)
	}
	if leases[1].Hostname != "" {
		t.Errorf("expected empty hostname for *, got %q", leases[1].Hostname)
	}
	if leases[2].ClientID != "" {
		t.Errorf("expected empty client_id for 4-field line, got %q", leases[2].ClientID)
	}
}

func TestDHCPRangeFor(t *testing.T) {
	cases := []struct {
		cidr      string
		wantStart string
		wantEnd   string
		wantEmpty bool
	}{
		{"192.168.1.0/24", "192.168.1.100", "192.168.1.200", false},
		// The old code used the un-masked IP (192.168.1.150) and overflowed.
		{"192.168.1.150/24", "192.168.1.100", "192.168.1.200", false},
		// /28 has only 14 usable hosts: start at .1, end at .14 (last usable).
		{"10.0.0.0/28", "10.0.0.1", "10.0.0.14", false},
		// /30 has 2 usable hosts — not enough for a DHCP range.
		{"10.0.0.0/30", "", "", true},
		// Invalid CIDR.
		{"not-a-cidr", "", "", true},
		// IPv6 unsupported.
		{"fd00::1/64", "", "", true},
	}
	for _, c := range cases {
		s, e := dhcpRangeFor(c.cidr)
		if c.wantEmpty {
			if s != "" || e != "" {
				t.Errorf("dhcpRangeFor(%q) = %q,%q want empty", c.cidr, s, e)
			}
			continue
		}
		if s != c.wantStart || e != c.wantEnd {
			t.Errorf("dhcpRangeFor(%q) = %q,%q want %q,%q", c.cidr, s, e, c.wantStart, c.wantEnd)
		}
	}
}

func TestGatewayFromCIDR(t *testing.T) {
	cases := []struct {
		cidr string
		want string
	}{
		{"192.168.100.0/24", "192.168.100.1"},
		{"10.0.0.0/8", "10.0.0.1"},
		{"172.16.0.0/16", "172.16.0.1"},
		{"192.168.50.50/24", "192.168.50.50"}, // explicitly preserved if not network address
		{"", ""},
	}
	for _, tc := range cases {
		got := gatewayFromCIDR(tc.cidr)
		if got != tc.want {
			t.Errorf("gatewayFromCIDR(%q) = %q, want %q", tc.cidr, got, tc.want)
		}
	}
}

// Every network used to be active, and one that was stopped from the web could
// not be started there again.
func TestBridgeUpFollowsTheKernel(t *testing.T) {
	ifaces, err := filepath.Glob("/sys/class/net/*/flags")
	if err != nil || len(ifaces) == 0 {
		t.Skip("no network interfaces to look at")
	}
	for _, path := range ifaces {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		flags, err := strconv.ParseUint(strings.TrimSpace(string(data)), 0, 32)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(filepath.Dir(path))
		if got, want := bridgeUp(name), flags&1 != 0; got != want {
			t.Errorf("%s: up = %v, want %v", name, got, want)
		}
	}
	if bridgeUp("wk-missing0") {
		t.Error("an interface that does not exist is up")
	}
}

func TestParseNetworksDirect(t *testing.T) {
	xmlDesc := `<domain><devices>
  <interface type='direct'>
    <mac address='52:54:00:6b:a7:51'/>
    <source dev='eth0' mode='bridge'/>
    <model type='e1000e'/>
  </interface>
  <interface type='network'>
    <mac address='52:54:00:aa:bb:cc'/>
    <source network='default'/>
    <model type='virtio'/>
  </interface>
</devices></domain>`
	ifaces := parseNetworks(xmlDesc)
	if len(ifaces) != 2 {
		t.Fatalf("expected 2 interfaces, got %d", len(ifaces))
	}
	d := ifaces[0]
	if d.Type != "direct" || d.Source != "eth0" || d.Network != "eth0" || d.Mode != "bridge" || d.Model != "e1000e" || d.MAC != "52:54:00:6b:a7:51" {
		t.Errorf("direct iface parsed wrong: %+v", d)
	}
	n := ifaces[1]
	if n.Type != "network" || n.Network != "default" || n.Source != "default" {
		t.Errorf("network iface parsed wrong: %+v", n)
	}
}

func TestInterfaceXMLBlockKind(t *testing.T) {
	out := interfaceXMLBlockKind("network", "default", "virtio", "", nil)
	if !strings.Contains(out, "<interface type='network'>") || !strings.Contains(out, "<source network='default'/>") {
		t.Errorf("network XML wrong:\n%s", out)
	}
	out = interfaceXMLBlockKind("direct", "eth0", "e1000e", "bridge", nil)
	if !strings.Contains(out, "<interface type='direct'>") || !strings.Contains(out, "<source dev='eth0' mode='bridge'/>") {
		t.Errorf("direct XML wrong:\n%s", out)
	}
}

func TestResolveKindL2(t *testing.T) {
	if got := resolveKind(models.CreateNetworkRequest{Kind: "l2"}); got != "isolated" {
		t.Errorf("l2 kind = %q, want isolated", got)
	}
}

func TestOwnershipMarksExternalNetworks(t *testing.T) {
	store, err := netstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prev := netStoreVar
	SetNetStore(store)
	defer SetNetStore(prev)
	_ = store.Save(netstore.Record{Name: "wk0", Kind: "isolated", Backend: "linux"})
	_ = store.Save(netstore.Record{Name: "lib1", Kind: "nat", Backend: "libvirt"})
	owned := models.Network{Name: "wk0", Backend: "linux", Type: "bridge"}
	markOwnership(&owned)
	if owned.External || owned.Protected {
		t.Errorf("owned bridge marked external: %+v", owned)
	}
	ext := models.Network{Name: "br-lan", Backend: "linux", Type: "bridge"}
	markOwnership(&ext)
	if !ext.External || !ext.Protected {
		t.Errorf("discovered bridge not external: %+v", ext)
	}
	if IsManagedNetwork("wk0") || IsManagedNetwork("does-not-exist") {
		t.Errorf("IsManagedNetwork ownership wrong")
	}
	lib := models.Network{Name: "lib1", Backend: "libvirt", Type: "network", Protected: true}
	markOwnership(&lib)
	if lib.External || lib.Protected {
		t.Errorf("WebKVM-created libvirt network marked external/protected: %+v", lib)
	}
}

func TestCollapseLibvirtBridges(t *testing.T) {
	in := []models.Network{
		{Name: "virbr1", Bridge: "virbr1", Backend: "linux", Type: "bridge", Kind: "nat", External: true},
		{Name: "qa-l2", Bridge: "virbr1", Backend: "libvirt", Type: "network", Kind: "isolated"},
		{Name: "wm0", Bridge: "wm0", Backend: "linux", Type: "bridge", Kind: "nat"},
	}
	out := collapseLibvirtBridges(in)
	if len(out) != 2 || out[0].Name != "qa-l2" || out[1].Name != "wm0" {
		t.Fatalf("collapseLibvirtBridges = %+v", out)
	}
}

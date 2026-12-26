package libvirt

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"webkvm/internal/models"
	"webkvm/internal/netstore"
	"webkvm/internal/sysutil"
)

func bootHost(t *testing.T) *sysutil.MockCommandRunner {
	t.Helper()
	dir, units, runner, store := bootDir, bootUnitDir, bootRunner, netStoreVar
	t.Cleanup(func() { bootDir, bootUnitDir, bootRunner, netStoreVar = dir, units, runner, store })
	mock := &sysutil.MockCommandRunner{}
	bootDir, bootUnitDir, bootRunner = t.TempDir(), t.TempDir(), mock
	s, err := netstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	netStoreVar = s
	return mock
}

func TestBridgeBootScript(t *testing.T) {
	bootHost(t)
	for _, tc := range []struct {
		name      string
		b         bridgeBoot
		has, lack []string
	}{
		{"nat", bridgeBoot{name: "wkt1", nat: true, address: "10.77.0.1/24", dummy: "wkt1-d", up: true},
			[]string{"[ -e /sys/class/net/wkt1 ] && exit 0", "ip link add name wkt1 type bridge", "ip link set wkt1-d master wkt1", "ip addr add 10.77.0.1/24 dev wkt1", "ip_forward=1", "ip link set wkt1 up"},
			[]string{"vlan_filtering", "mtu", "stp_state", "default via"}},
		{"trunk", bridgeBoot{name: "wkt2", vlanAware: true, mtu: 9000, dummy: "wkt2-d", up: true},
			[]string{"vlan_filtering 1", "ip link set dev wkt2 mtu 9000"},
			[]string{"ip addr add", "ip_forward"}},
		{"left stopped", bridgeBoot{name: "wkt3", dummy: "wkt3-d"},
			[]string{"ip link add name wkt3 type bridge"},
			[]string{"ip link set wkt3 up"}},
		{"two cards", bridgeBoot{name: "wkt4", ports: []string{"enp3s0", "enp4s0"}, address: "192.0.2.5/24", gateway: "192.0.2.1", up: true},
			[]string{"stp_state 1", "|| p=enp3s0", "ip link set $p master wkt4", "the card enp4s0 is not on this host", "ip route append default via 192.0.2.1 dev wkt4"},
			nil},
		{"address of the host", bridgeBoot{name: "wkt5", ports: []string{"enp3s0"}, manual: true, up: true},
			[]string{bootManual, "exit 0"},
			[]string{"ip link", "ip addr"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := tc.b.script()
			for _, s := range tc.has {
				if !strings.Contains(script, s) {
					t.Errorf("no %q in:\n%s", s, script)
				}
			}
			for _, s := range tc.lack {
				if strings.Contains(script, s) {
					t.Errorf("%q in:\n%s", s, script)
				}
			}
			path := filepath.Join(t.TempDir(), "s.sh")
			if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command("sh", "-n", path).CombinedOutput(); err != nil {
				t.Errorf("sh does not read it: %v %s\n%s", err, out, script)
			}
			if err := keepBridge(tc.b); err != nil {
				t.Fatal(err)
			}
			_, uerr := os.Stat(bootUnitPath(tc.b.name))
			if (uerr == nil) == tc.b.manual {
				t.Errorf("unit: %v, manual %v", uerr, tc.b.manual)
			}
			if kept, up := bridgeKept(tc.b.name); !kept || up != (tc.b.up && !tc.b.manual) {
				t.Errorf("kept %v, up %v", kept, up)
			}
		})
	}
}

func TestKeepBridgeRefusesNamesForAShell(t *testing.T) {
	bootHost(t)
	for _, name := range []string{"", "a b", "a;b", "$(id)", "../x", "a/b", "-a", "muchtoolongname1"} {
		if err := keepBridge(bridgeBoot{name: name, up: true}); err == nil {
			t.Errorf("%q was taken", name)
		}
	}
	if files, _ := os.ReadDir(bootDir); len(files) != 0 {
		t.Errorf("left %v", files)
	}
}

// A network this host lost is listed as stopped, is not made twice and can be
// removed.
func TestNetworkWithoutItsBridge(t *testing.T) {
	mock := bootHost(t)
	if err := netStoreVar.Save(netstore.Record{Name: "wkt9", Kind: "nat", CIDR: "10.77.0.0/24", DHCPStart: "10.77.0.100", DHCPEnd: "10.77.0.200"}); err != nil {
		t.Fatal(err)
	}
	if err := keepBridge(bridgeBoot{name: "wkt9", nat: true, address: "10.77.0.1/24", up: true}); err != nil {
		t.Fatal(err)
	}
	c := &Connector{}
	nets, err := c.ListNetworks()
	if err != nil {
		t.Fatal(err)
	}
	var got models.Network
	for _, n := range nets {
		if n.Name == "wkt9" {
			got = n
		}
	}
	if got.Active || !got.Autostart || got.Kind != "nat" || got.CIDR != "10.77.0.0/24" || !got.DHCP {
		t.Errorf("listed as %+v", got)
	}
	if _, err := c.CreateNetwork(models.CreateNetworkRequest{Name: "wkt9", Kind: "isolated"}); !errors.Is(err, ErrNetworkExists) {
		t.Errorf("create: %v", err)
	}
	off := false
	if _, err := c.UpdateNetwork("wkt9", models.UpdateNetworkRequest{Autostart: &off}); !errors.Is(err, ErrNetworkStopped) {
		t.Errorf("update: %v", err)
	}
	if err := c.DeleteNetwork("wkt9"); err != nil {
		t.Fatal(err)
	}
	if kept, _ := bridgeKept("wkt9"); kept {
		t.Error("still kept")
	}
	if _, ok := netStoreVar.Get("wkt9"); ok {
		t.Error("still in the store")
	}
	if err := c.DeleteNetwork("wkt9"); !errors.Is(err, ErrNetworkNotFound) {
		t.Errorf("second delete: %v", err)
	}
	_ = mock
}

func TestStartsAtBootWithoutAScript(t *testing.T) {
	bootHost(t)
	if err := netStoreVar.Save(netstore.Record{Name: "wkt7", Kind: "direct", Interface: "enp3s0"}); err != nil {
		t.Fatal(err)
	}
	if startsAtBoot("wkt7") {
		t.Error("a direct network made before WebKVM kept them does not come back")
	}
	if !startsAtBoot("wkt8") {
		t.Error("a bridge of the host does")
	}
	if err := setStartsAtBoot("wkt8", false); !errors.Is(err, ErrNetworkOfHost) {
		t.Errorf("a bridge of the host: %v", err)
	}
	if err := setStartsAtBoot("wkt7", true); err != nil || !startsAtBoot("wkt7") {
		t.Errorf("asked for: %v", err)
	}
	if err := netStoreVar.Save(netstore.Record{Name: "wkt6", Kind: "direct", Interface: "enp3s0", MovedIPv4: "192.0.2.5/24"}); err != nil {
		t.Fatal(err)
	}
	if err := setStartsAtBoot("wkt6", true); !errors.Is(err, ErrNetworkNotAtBoot) {
		t.Errorf("the address of the host: %v", err)
	}
}

func TestRequestOfLeavesOutTheAddressOfTheCard(t *testing.T) {
	r := requestOf(netstore.Record{Name: "b", Kind: "direct", Interface: "e", CIDR: "192.0.2.5/24", MovedIPv4: "192.0.2.5/24", Gateway: "192.0.2.1"})
	if r.CIDR != "" || r.Gateway != "192.0.2.1" {
		t.Errorf("%+v", r)
	}
	if r := requestOf(netstore.Record{CIDR: "10.0.0.1/24", MovedIPv4: "192.0.2.5/24"}); r.CIDR != "10.0.0.1/24" {
		t.Errorf("%+v", r)
	}
}

func TestVLANOnABridgeThatIgnoresIt(t *testing.T) {
	c := &Connector{}
	tag, none := 20, 0
	for _, tc := range []struct {
		bridge string
		tag    *int
	}{{"nosuchbr0", &tag}, {"nosuchbr0", nil}, {"nosuchbr0", &none}} {
		if err := c.vlanWorks(tc.bridge, tc.tag); err != nil {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	bridges := listLinuxBridges()
	for _, br := range bridges {
		err := c.vlanWorks(br, &tag)
		if errors.Is(err, ErrVLANUnaware) == bridgeFiltersVLANs(br) {
			t.Errorf("%s: %v", br, err)
		}
		card := "<interface type='bridge'><source bridge='" + br + "'/><vlan><tag id='20'/></vlan>\n</interface>"
		if got := c.cardVLANWorks(card); (got == nil) != (err == nil) {
			t.Errorf("%s: the card gives %v, the tag %v", br, got, err)
		}
		if err := c.vlanWorks(br, nil); err != nil {
			t.Error(err)
		}
	}
	if err := c.cardVLANWorks("<interface><source bridge='nosuchbr0'/></interface>"); err != nil {
		t.Error(err)
	}
}

func TestDefaultRouteOfACard(t *testing.T) {
	const table = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth1	00000000	0100000A	0003	0	0	50	00000000	0	0	0
eth0	0001A8C0	00000000	0001	0	0	100	00FFFFFF	0	0	0
eth0	00000000	0101A8C0	0003	0	0	100	00000000	0	0	0
wg0	00000000	00000000	0001	0	0	0	00000000	0	0	0
tun0	00000000	0100080A	0003	0	0	0	00000080	0	0	0
`
	got, ok := parseDefaultRoute(table, "eth0")
	if want := (defaultRoute{"192.168.1.1", 100}); !ok || got != want {
		t.Fatalf("got %+v %v, want %+v", got, ok, want)
	}
	if b := got.before(); b.metric != 99 || b.gateway != got.gateway {
		t.Errorf("before: %+v", b)
	}
	if b := (defaultRoute{"192.0.2.1", 0}).before(); b.metric != 0 {
		t.Errorf("before: %+v", b)
	}
	for _, iface := range []string{"eth2", "wg0", "tun0"} {
		if r, ok := parseDefaultRoute(table, iface); ok {
			t.Errorf("%s: %+v", iface, r)
		}
	}
}

func TestBridgeThatTookTheAddressOfTheHost(t *testing.T) {
	bootHost(t)
	for _, rec := range []netstore.Record{
		{Name: "wkt1", Kind: "direct", Interface: "e", MovedIPv4: "192.0.2.5/24"},
		{Name: "wkt2", Kind: "direct", Interface: "e"},
		{Name: "wkt3", Kind: "nat"},
	} {
		if err := netStoreVar.Save(rec); err != nil {
			t.Fatal(err)
		}
		if got := tookHostAddress(rec.Name); got != (rec.MovedIPv4 != "") {
			t.Errorf("%s: %v", rec.Name, got)
		}
	}
	if !IsManagedBridge("vmbr0") || tookHostAddress("nosuch") {
		t.Error("the primary bridge is always protected")
	}
}

// Another card in the computer, or a new kernel, can change the names.
func TestBridgeBootFindsTheCardByAddress(t *testing.T) {
	const mac = "52:54:00:aa:bb:01"
	for name, tc := range map[string]struct {
		cards map[string]string
		want  string
	}{
		"same name":     {map[string]string{"eth1": mac, "eth0": "52:54:00:aa:bb:02"}, "eth1"},
		"other name":    {map[string]string{"ens19": mac, "ens18": "52:54:00:aa:bb:02"}, "ens19"},
		"names swapped": {map[string]string{"eth0": mac, "eth1": "52:54:00:aa:bb:02"}, "eth0"},
		"new card":      {map[string]string{"eth1": "52:54:00:aa:bb:03"}, "eth1"},
	} {
		t.Run(name, func(t *testing.T) {
			net := t.TempDir()
			for card, address := range tc.cards {
				if err := os.MkdirAll(filepath.Join(net, card, "device"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(net, card, "address"), []byte(address+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			b := bridgeBoot{name: "wkt6", ports: []string{"eth1"}, macs: map[string]string{"eth1": mac}, up: true}
			script := "ip() { echo \"ip $*\"; }\n" + strings.ReplaceAll(b.script(), "/sys/class/net", net)
			out, err := exec.Command("sh", "-c", script).CombinedOutput()
			if err != nil || !strings.Contains(string(out), "ip link set "+tc.want+" master wkt6\n") {
				t.Errorf("%v\n%s", err, out)
			}
		})
	}
}

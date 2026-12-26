package libvirt

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"webkvm/internal/models"
	"webkvm/internal/netstore"
)

// dnsmasqHelp is what "dnsmasq --help" says.
var dnsmasqHelp string

// dhcpHost is bootHost with its own folder of leases, on a host with or without
// SELinux. It returns the commands that were run.
func dhcpHost(t *testing.T, selinux bool, fail func(cmd string) bool) *[]string {
	t.Helper()
	mock := bootHost(t)
	leases, sel, wait := leaseDir, selinuxDir, dhcpSettles
	t.Cleanup(func() { leaseDir, selinuxDir, dhcpSettles = leases, sel, wait })
	leaseDir, selinuxDir, dhcpSettles = t.TempDir(), t.TempDir(), 0
	if selinux {
		writeFile(t, filepath.Join(selinuxDir, "enforce"), "1")
	}
	ran := &[]string{}
	mock.Handler = func(_ context.Context, name string, args ...string) ([]byte, error) {
		cmd := strings.Join(append([]string{name}, args...), " ")
		if cmd == "dnsmasq --help" {
			return []byte(dnsmasqHelp), nil
		}
		*ran = append(*ran, cmd)
		if fail != nil && fail(cmd) {
			return []byte("it says why\n"), errors.New("exit status 3")
		}
		return nil, nil
	}
	return ran
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestLeasesOutOfEtcWithSELinux(t *testing.T) {
	for _, selinux := range []bool{false, true} {
		ran := dhcpHost(t, selinux, nil)
		if err := configureBridgeDHCP("wkt1", "10.77.0.1/24", "10.77.0.10", "10.77.0.20", nil, nil); err != nil {
			t.Fatal(err)
		}
		dir := bootDir
		if selinux {
			dir = leaseDir
		}
		if got := leaseFilePath("wkt1"); filepath.Dir(got) != dir {
			t.Errorf("SELinux %v: leases in %s, want them in %s", selinux, got, dir)
		}
		if !slices.Contains(*ran, "systemctl restart webkvm-wkt1-dnsmasq.service") {
			t.Errorf("not started: %v", *ran)
		}
	}
}

// A DHCP that stops at once is an error with what dnsmasq said, and what was
// there before stays.
func TestDHCPThatDoesNotStart(t *testing.T) {
	broken := false
	dhcpHost(t, false, func(cmd string) bool {
		return broken && strings.Contains(cmd, "is-active") || strings.HasPrefix(cmd, "journalctl")
	})
	if err := configureBridgeDHCP("wkt1", "10.77.0.1/24", "10.77.0.10", "10.77.0.20", nil, nil); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, dhcpConfPath("wkt1"))
	broken = true
	err := configureBridgeDHCP("wkt1", "10.77.0.1/24", "10.77.0.30", "10.77.0.40", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "it says why") {
		t.Errorf("error: %v", err)
	}
	if got := readFile(t, dhcpConfPath("wkt1")); got != before {
		t.Errorf("the configuration is now:\n%s", got)
	}
}

func TestMoveLeasesOutOfEtc(t *testing.T) {
	ran := dhcpHost(t, true, nil)
	old := filepath.Join(bootDir, "wkt1-dnsmasq.leases")
	writeFile(t, old, "1 52:54:00:00:00:01 10.77.0.10 vm *\n")
	writeFile(t, dhcpConfPath("wkt1"), "port=0\ndhcp-leasefile="+old+"\nuser=root\n")
	moveLeasesOutOfEtc()
	now := filepath.Join(leaseDir, "dnsmasq.wkt1.leases")
	if got := readFile(t, dhcpConfPath("wkt1")); got != "port=0\ndhcp-leasefile="+now+"\nuser=root\n" {
		t.Errorf("configuration:\n%s", got)
	}
	if got := readFile(t, now); !strings.Contains(got, "10.77.0.10") {
		t.Errorf("leases: %q", got)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("the old leases are still there")
	}
	// Its bridge is not there: who makes it starts the DHCP.
	if len(*ran) != 0 {
		t.Errorf("ran %v", *ran)
	}
}

const oldInstallerDHCP = `# webkvm vmbr1 DHCP
port=0
interface=vmbr1
bind-interfaces
listen-address=100.0.0.1
dhcp-range=100.0.0.100,100.0.0.200,255.255.255.0,12h
dhcp-option=option:router,100.0.0.1
dhcp-option=option:dns-server,1.1.1.1
`

// The network that the installer made is lost after a restart on some hosts.
func TestAdoptInstallerNetwork(t *testing.T) {
	if isLinuxBridge(installerNetwork) {
		t.Skip("this host has a " + installerNetwork)
	}
	ran := dhcpHost(t, false, nil)
	files, zone := oldInstallerFiles, installerOldZone
	t.Cleanup(func() { oldInstallerFiles, installerOldZone = files, zone })
	dir := t.TempDir()
	installerOldZone = filepath.Join(dir, "internal.xml")
	ours, theirs := filepath.Join(dir, "webkvm-dummy0.service"), filepath.Join(dir, "vmbr1.network")
	oldInstallerFiles = []string{ours, theirs}

	AdoptInstallerNetwork()
	if _, known := netStoreVar.Get(installerNetwork); known || len(*ran) != 0 {
		t.Fatalf("adopted a network that is not there: %v", *ran)
	}

	writeFile(t, ours, "# Managed by webkvm\n")
	writeFile(t, theirs, "[Match]\nName=vmbr1\n")
	writeFile(t, installerOldZone, `<zone><interface name="vmbr1"/></zone>`)
	writeFile(t, dhcpConfPath(installerNetwork), oldInstallerDHCP)
	AdoptInstallerNetwork()
	rec, _ := netStoreVar.Get(installerNetwork)
	if rec.Kind != "nat" || rec.CIDR != "100.0.0.1/24" || rec.DHCPStart != "100.0.0.100" || rec.DHCPEnd != "100.0.0.200" || !slices.Equal(rec.DNS, []string{"1.1.1.1"}) {
		t.Errorf("recorded as %+v", rec)
	}
	if kept, up := bridgeKept(installerNetwork); !kept || !up {
		t.Errorf("kept %v, up %v", kept, up)
	}
	if _, err := os.Stat(ours); err == nil {
		t.Error("the old unit is still there")
	}
	if _, err := os.Stat(theirs); err != nil {
		t.Error("removed a file that is not ours")
	}
	for _, cmd := range []string{
		"systemctl disable webkvm-dummy0.service",
		"firewall-cmd --permanent --zone=internal --remove-interface=vmbr1",
		"/bin/sh " + bootScriptPath(installerNetwork),
		"systemctl restart webkvm-vmbr1-dnsmasq.service",
	} {
		if !slices.Contains(*ran, cmd) {
			t.Errorf("did not run %q: %v", cmd, *ran)
		}
	}
	*ran = nil
	AdoptInstallerNetwork()
	if len(*ran) != 0 {
		t.Errorf("done twice: %v", *ran)
	}
}

// The installer writes the files of vmbr1 as WebKVM does, so that the panel
// takes it as one of its networks.
func TestInstallerWritesTheSameNetwork(t *testing.T) {
	setup, err := os.ReadFile("../../../scripts/setup-network.sh")
	if err != nil {
		t.Skip(err)
	}
	b := bridgeBoot{name: installerNetwork, nat: true, address: "100.0.0.1/24", dummy: dummyNameFor(installerNetwork), up: true}
	text := strings.NewReplacer("${VM1_BR}", b.name, "${VM1_DUMMY}", b.dummy, "${VM1_IP}", b.address, "${script}", "/etc/webkvm/vmbr1-bridge.sh").Replace(string(setup))
	for what, want := range map[string]string{"script": b.script(), "unit": b.unit()} {
		if !strings.Contains(text, "\""+want+"\"") {
			t.Errorf("setup-network.sh does not write this %s:\n%s", what, want)
		}
	}
}

func TestGuestNetworksKinds(t *testing.T) {
	bridges := listLinuxBridges()
	if len(bridges) == 0 {
		t.Skip("this host has no bridges")
	}
	bootHost(t)
	for _, br := range bridges {
		if err := netStoreVar.Save(netstore.Record{Name: br, Kind: "nat", DHCPStart: "10.77.0.10"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range GuestNetworks() {
		if n.Kind != "nat" || !n.DHCP {
			t.Errorf("%+v", n)
		}
	}
}

func TestNetworkOnACardOfOpenMediaVault(t *testing.T) {
	bootHost(t)
	conf := omvConfig
	t.Cleanup(func() { omvConfig = conf })
	omvConfig = filepath.Join(t.TempDir(), "config.xml")
	if omvManages("enp3s0") {
		t.Error("managed on a host without OpenMediaVault")
	}
	writeFile(t, omvConfig, "<interface><type>ethernet</type><devicename>enp3s0</devicename></interface>")
	if omvManages("enp3s0.5") || !omvManages("enp3s0") {
		t.Error("the card in its configuration is the one it manages")
	}
	_, err := (&Connector{}).CreateNetwork(models.CreateNetworkRequest{Name: "vmbr7", Kind: "direct", Interface: "enp3s0"})
	if !errors.Is(err, ErrNetworkOfOMV) {
		t.Errorf("create: %v", err)
	}
}

// A clone sends the identifier of the VM that it comes from. With only the MAC to
// go by, each one gets its address.
func TestGuestsAreKnownByTheirMAC(t *testing.T) {
	defer func() { dnsmasqHelp = "" }()
	dnsmasqHelp = "    --dhcp-ignore-clid    Ignore client identifier\n"
	dhcpHost(t, false, nil)
	if err := configureBridgeDHCP("wkt1", "10.77.0.1/24", "10.77.0.10", "10.77.0.20", nil, []models.DHCPReservation{{MAC: "52:54:00:00:00:01", IP: "10.77.0.11"}}); err != nil {
		t.Fatal(err)
	}
	conf := readFile(t, dhcpConfPath("wkt1"))
	if !strings.HasSuffix(conf, "\ndhcp-ignore-clid\n") {
		t.Errorf("a new network:\n%s", conf)
	}

	old := strings.TrimSuffix(conf, "dhcp-ignore-clid\n")
	writeFile(t, dhcpConfPath("wkt1"), old)
	identifyGuestsByMAC()
	identifyGuestsByMAC()
	if got := readFile(t, dhcpConfPath("wkt1")); got != conf {
		t.Errorf("a network of an earlier version:\n%s", got)
	}

	dnsmasqHelp = "    --dhcp-range    Enable DHCP\n" // dnsmasq 2.79 stops at an option that it does not know
	writeFile(t, dhcpConfPath("wkt1"), old)
	identifyGuestsByMAC()
	if got := readFile(t, dhcpConfPath("wkt1")); got != old {
		t.Errorf("with an old dnsmasq:\n%s", got)
	}
}

func TestLastLeasePerMAC(t *testing.T) {
	got := lastLeasePerMAC("100 52:54:00:00:00:01 10.0.0.5 * 01:aa\n" +
		"300 52:54:00:00:00:01 10.0.0.6 web ff:bb\n" +
		"200 52:54:00:00:00:02 10.0.0.7 * *\n" +
		"0 52:54:00:00:00:03 10.0.0.8 * *\n" +
		"900 52:54:00:00:00:03 10.0.0.9 * *\n" +
		"duid 00:01:00:01\n")
	want := "300 52:54:00:00:00:01 10.0.0.6 web ff:bb\n200 52:54:00:00:00:02 10.0.0.7 * *\n0 52:54:00:00:00:03 10.0.0.8 * *\n"
	if got != want {
		t.Errorf("got\n%s", got)
	}
}

package vzdump

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const adguardConf = `arch: amd64
cores: 1
features: nesting=1
hostname: adguard
memory: 512
net0: name=eth0,bridge=vmbr0,gw=192.168.1.1,hwaddr=BC:24:11:E6:BE:2B,ip=192.168.1.3/24,type=veth
onboot: 1
ostype: debian
unprivileged: 1
`

// The importer used to drop netN entirely, so the container came up with no
// NIC. AdGuard is exactly this shape: one bridged NIC with a static address.
func TestPctConfKeepsNetworkAndFlags(t *testing.T) {
	info := parsePctConf(adguardConf)
	if len(info.nets) != 1 {
		t.Fatalf("nets = %d, want 1", len(info.nets))
	}
	n := info.nets[0]
	if n.name != "eth0" || n.bridge != "vmbr0" || n.ip != "192.168.1.3/24" || n.gw != "192.168.1.1" {
		t.Fatalf("net parsed wrong: %+v", n)
	}
	if !info.nesting || !info.onboot {
		t.Fatalf("flags lost: nesting=%v onboot=%v", info.nesting, info.onboot)
	}
	if info.priv {
		t.Fatal("unprivileged=1 must not set security.privileged")
	}
}

func TestBackupYAMLCarriesTheNIC(t *testing.T) {
	info := parsePctConf(adguardConf)
	if err := info.sanitize("webkvm-incus"); err != nil {
		t.Fatalf("sanitize: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(buildBackupYAML(info, "webkvm-incus")), &doc); err != nil {
		t.Fatalf("yaml: %v", err)
	}
	ct := doc["container"].(map[string]any)
	devices := ct["devices"].(map[string]any)
	nic, ok := devices["eth0"].(map[string]any)
	if !ok {
		t.Fatalf("no eth0 device: %#v", devices)
	}
	if nic["parent"] != "br0" {
		t.Fatalf("parent = %v, want br0 (vmbr0 maps to br0)", nic["parent"])
	}
	// The address stays inside the container: Incus rejects it on an
	// unmanaged bridge, which is what br0 is on a WebKVM host.
	if _, ok := nic["ipv4.address"]; ok {
		t.Fatalf("NIC must not carry ipv4.address: %#v", nic)
	}
	if nic["hwaddr"] != "BC:24:11:E6:BE:2B" {
		t.Fatalf("hwaddr = %v", nic["hwaddr"])
	}
	cfg := ct["config"].(map[string]any)
	if cfg["security.nesting"] != "true" || cfg["boot.autostart"] != "true" {
		t.Fatalf("config flags lost: %#v", cfg)
	}
	if _, ok := cfg["security.privileged"]; ok {
		t.Fatal("unprivileged container must not be marked privileged")
	}
}

func TestDHCPNICGetsNoStaticAddress(t *testing.T) {
	info := parsePctConf("hostname: c1\nnet0: name=eth0,bridge=vmbr1,ip=dhcp,type=veth\n")
	if err := info.sanitize("pool"); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	_ = yaml.Unmarshal([]byte(buildBackupYAML(info, "pool")), &doc)
	nic := doc["container"].(map[string]any)["devices"].(map[string]any)["eth0"].(map[string]any)
	if nic["parent"] != "br1" {
		t.Fatalf("parent = %v", nic["parent"])
	}
	if _, ok := nic["ipv4.address"]; ok {
		t.Fatalf("dhcp NIC must not carry ipv4.address: %#v", nic)
	}
}

func TestNoNetMeansNoNIC(t *testing.T) {
	info := parsePctConf("hostname: c1\n")
	if err := info.sanitize("pool"); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	_ = yaml.Unmarshal([]byte(buildBackupYAML(info, "pool")), &doc)
	devices := doc["container"].(map[string]any)["devices"].(map[string]any)
	if len(devices) != 1 {
		t.Fatalf("expected only root, got %#v", devices)
	}
}

func TestInvalidNetworkIsRejected(t *testing.T) {
	for _, conf := range []string{
		"hostname: c1\nnet0: name=eth0,hwaddr=not-a-mac\n",
		"hostname: c1\nnet0: name=eth0,bridge=vmbr0\nnet1: name=eth0,bridge=vmbr0\n",
		"hostname: c1\nnet0: name=eth0,ip=999.1.1.1/24\n",
		"hostname: c1\nnet0: name=eth0,bridge=\"evil\\nsecurity.privileged\"\n",
	} {
		info := parsePctConf(conf)
		if err := info.sanitize("pool"); err == nil {
			t.Fatalf("accepted invalid config: %s", strings.ReplaceAll(conf, "\n", " | "))
		}
	}
}

// Exporting back to Proxmox must not lose the NIC either: the round trip is
// what restores a container onto a Proxmox node.
func TestExportWritesTheNICAndFlags(t *testing.T) {
	raw := `container:
  name: adguard
  architecture: amd64
  config:
    limits.cpu: "1"
    limits.memory: 512MB
    security.nesting: "true"
    boot.autostart: "true"
  devices:
    eth0:
      type: nic
      name: eth0
      parent: br0
      hwaddr: BC:24:11:E6:BE:2B
`
	var meta incusBackupMeta
	if err := yaml.Unmarshal([]byte(raw), &meta); err != nil {
		t.Fatal(err)
	}
	conf := buildPctConf(meta)
	for _, want := range []string{
		"net0: name=eth0,bridge=vmbr0,hwaddr=BC:24:11:E6:BE:2B,type=veth",
		"unprivileged: 1",
		"features: nesting=1",
		"onboot: 1",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("pct.conf missing %q:\n%s", want, conf)
		}
	}
}

const ifupdownConf = `auto lo
iface lo inet loopback

auto eth0
iface eth0 inet static
	address 192.168.1.3/24
	gateway 192.168.1.1
	dns-nameservers 1.1.1.1
`

func TestRewriteInterfacesKeepsDNSAndChangesAddress(t *testing.T) {
	out, addrs, changed := rewriteInterfaces(ifupdownConf, "eth0", NetPlan{Mode: NetStatic, Address: "192.168.1.171/24", Gateway: "192.168.1.1"})
	if !changed {
		t.Fatal("expected a rewrite")
	}
	if len(addrs) != 1 || addrs[0] != "192.168.1.3/24" {
		t.Fatalf("original address not reported: %#v", addrs)
	}
	if !strings.Contains(out, "address 192.168.1.171/24") || strings.Contains(out, "192.168.1.3") {
		t.Fatalf("address not replaced:\n%s", out)
	}
	if !strings.Contains(out, "dns-nameservers 1.1.1.1") {
		t.Fatalf("DNS line lost:\n%s", out)
	}
}

func TestRewriteInterfacesDHCPDropsStaticFields(t *testing.T) {
	out, _, changed := rewriteInterfaces(ifupdownConf, "eth0", NetPlan{Mode: NetDHCP})
	if !changed {
		t.Fatal("expected a rewrite")
	}
	if !strings.Contains(out, "iface eth0 inet dhcp") {
		t.Fatalf("not dhcp:\n%s", out)
	}
	for _, bad := range []string{"address ", "gateway "} {
		if strings.Contains(out, bad) {
			t.Fatalf("%q survived:\n%s", bad, out)
		}
	}
}

func TestRewriteInterfacesKeepOnlyReports(t *testing.T) {
	out, addrs, changed := rewriteInterfaces(ifupdownConf, "eth0", NetPlan{Mode: NetKeep})
	if changed || out != ifupdownConf {
		t.Fatal("keep must not modify the file")
	}
	if len(addrs) != 1 || addrs[0] != "192.168.1.3/24" {
		t.Fatalf("addresses = %#v", addrs)
	}
}

func TestRewriteInterfacesAppendsWhenMissing(t *testing.T) {
	out, _, changed := rewriteInterfaces("auto lo\niface lo inet loopback\n", "eth0", NetPlan{Mode: NetStatic, Address: "10.0.0.5/24"})
	if !changed || !strings.Contains(out, "iface eth0 inet static") || !strings.Contains(out, "address 10.0.0.5/24") {
		t.Fatalf("block not appended:\n%s", out)
	}
}

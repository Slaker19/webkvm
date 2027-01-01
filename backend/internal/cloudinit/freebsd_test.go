package cloudinit

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestFreeBSDNetworkConfig(t *testing.T) {
	// nuageinit aborts on a match without a card, so DHCP sends no file.
	for _, cfg := range []Config{{}, {KeepNetwork: true}, {Networks: []NetworkConfig{{Interface: "eth0"}}}} {
		if got := freeBSDNetworkConfig(cfg); got != "" {
			t.Fatalf("network-config = %q, want none", got)
		}
	}

	cfg := Config{
		User: "ana", FreeBSD: true,
		MACs: []string{"52:54:00:AA:BB:CC"},
		Networks: []NetworkConfig{
			{Interface: "eth0", IPv4: "192.0.2.5/24", Gateway4: "192.0.2.1", DNS: []string{"192.0.2.1", " "}},
			{Interface: "eth1"},
		},
	}
	doc := freeBSDNetworkConfig(cfg)
	var got struct {
		Ethernets map[string]struct {
			Match     map[string]string
			Addresses []string
			Gateway4  string
			DHCP4     bool `yaml:"dhcp4"`
		}
	}
	if err := yaml.Unmarshal([]byte(doc), &got); err != nil {
		t.Fatal(err)
	}
	first, second := got.Ethernets["card0"], got.Ethernets["vtnet1"]
	if first.Match["macaddress"] != "52:54:00:aa:bb:cc" || len(first.Addresses) != 1 || first.Gateway4 != "192.0.2.1" {
		t.Fatalf("static card = %+v\n%s", first, doc)
	}
	if !second.DHCP4 || second.Match != nil {
		t.Fatalf("DHCP card = %+v\n%s", second, doc)
	}
	if strings.Contains(doc, "set-name") {
		t.Fatalf("nuageinit would rename the card:\n%s", doc)
	}

	// nuageinit cannot write the DNS servers of network-config by itself.
	for _, extra := range []string{"", "#cloud-config\npackages: [htop]\n"} {
		c := cfg
		c.CustomUserData = extra
		if extra != "" {
			c.User = "" // the text of the operator is the whole document
		}
		var ud struct {
			WriteFiles []struct{ Path, Content string } `yaml:"write_files"`
		}
		if err := yaml.Unmarshal([]byte(BuildUserData(c)), &ud); err != nil {
			t.Fatal(err)
		}
		if len(ud.WriteFiles) != 1 || ud.WriteFiles[0].Path != "/etc/resolv.conf" || ud.WriteFiles[0].Content != "nameserver 192.0.2.1\n" {
			t.Fatalf("write_files = %+v", ud.WriteFiles)
		}
	}
}

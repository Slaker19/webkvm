package netprofiles

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"webkvm/internal/netstore"
	"webkvm/internal/sysutil"
)

// Excerpts captured on Debian 13; VLAN 42 and bond lines are synthetic.
const links = `2: nic0: <BROADCAST,UP> mtu 1500 qdisc mq master vmbr0 state UP
    link/ether c8:ff:bf:08:6c:8a brd ff:ff:ff:ff:ff:ff
    bridge_slave state forwarding
4: vmbr0: <BROADCAST,UP> mtu 1500 qdisc noqueue state UP
    link/ether c8:ff:bf:08:6c:8a brd ff:ff:ff:ff:ff:ff
    bridge forward_delay 0 vlan_filtering 1 vlan_protocol 802.1Q
5: bond0: <BROADCAST,UP> mtu 9000 qdisc noqueue state UP
    link/ether 00:00:00:00:00:00 brd ff:ff:ff:ff:ff:ff
    bond mode active-backup
`
const vlans = `[{"ifname":"nic0","vlans":[{"vlan":1,"flags":["PVID","Egress Untagged"]},{"vlan":42}]},{"ifname":"vmbr0","vlans":[{"vlan":1,"flags":["PVID","Egress Untagged"]},{"vlan":42}]}]`

func TestProbeAndDiff(t *testing.T) {
	ns, err := netstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = ns.Save(netstore.Record{Name: "vmbr0"}); err != nil {
		t.Fatal(err)
	}
	runner := &sysutil.MockCommandRunner{Handler: func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name {
		case "ip":
			return []byte(links), nil
		case "bridge":
			return []byte(vlans), nil
		}
		return nil, fmt.Errorf("unexpected %s", name)
	}}
	o, err := Probe(context.Background(), runner, "node-b", ns)
	if err != nil {
		t.Fatal(err)
	}
	if !o.Links["vmbr0"].Managed || len(o.Links["vmbr0"].VLANs[42]) != 2 {
		t.Fatalf("probe: %+v", o)
	}
	p := Profile{Name: "lan", Bridge: "vmbr0", VLAN: 42, MTU: 1500, Mode: "bridge"}
	if d := Diff(p, o); len(d) != 0 {
		t.Fatal(d)
	}
	for _, tc := range []struct {
		name string
		p    Profile
		code DifferenceType
	}{
		{"missing", Profile{Name: "x", Bridge: "absent", MTU: 1500, Mode: "bridge"}, BridgeMissing},
		{"vlan", Profile{Name: "x", Bridge: "vmbr0", VLAN: 99, MTU: 1500, Mode: "bridge"}, VLANMissing},
		{"mtu", Profile{Name: "x", Bridge: "vmbr0", MTU: 9000, Mode: "bridge"}, MTUMismatch},
		{"mode", Profile{Name: "x", Bridge: "bond0", MTU: 9000, Mode: "bridge"}, ModeMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Diff(tc.p, o)
			if len(d) != 1 || d[0].Type != tc.code {
				t.Fatalf("%+v", d)
			}
		})
	}
}
func TestStore(t *testing.T) {
	dir := t.TempDir()
	s, e := Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	p := Profile{Name: "lan", Bridge: "vmbr0", MTU: 1500, Mode: "bridge"}
	if e = s.Save(p); e != nil {
		t.Fatal(e)
	}
	st, e := os.Stat(filepath.Join(dir, "netprofiles.json"))
	if e != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("mode %v %v", st, e)
	}
	s, e = Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	if got, ok := s.Get("lan"); !ok || got != p {
		t.Fatalf("%+v", got)
	}
	for _, v := range []Profile{{Name: "", Bridge: "br0", MTU: 1500, Mode: "bridge"}, {Name: "x", Bridge: "br0", VLAN: 4095, MTU: 1500, Mode: "bridge"}, {Name: "x", Bridge: "br0", MTU: 575, Mode: "bridge"}, {Name: "x", Bridge: "br0", MTU: 1500, Mode: "other"}} {
		if s.Save(v) == nil {
			t.Fatalf("accepted %+v", v)
		}
	}
}

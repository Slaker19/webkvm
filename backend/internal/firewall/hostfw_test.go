package firewall

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"webkvm/internal/sysutil"
)

// fakeHost replaces the commands of the host. answer gives the output of one, and
// false makes it fail.
func fakeHost(t *testing.T, answer func(cmd string) (string, bool)) *[]string {
	t.Helper()
	runner, dir := hostRunner, firewalldDir
	t.Cleanup(func() { hostRunner, firewalldDir = runner, dir })
	firewalldDir = filepath.Join(t.TempDir(), "firewalld")
	ran := &[]string{}
	hostRunner = &sysutil.MockCommandRunner{Handler: func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "iptables-restore" {
			args[len(args)-1] = "FILE"
		}
		cmd := strings.Join(append([]string{name}, args...), " ")
		*ran = append(*ran, cmd)
		if answer != nil {
			if out, ok := answer(cmd); !ok {
				return []byte(out), errors.New("exit status 1")
			} else {
				return []byte(out), nil
			}
		}
		return nil, nil
	}}
	return ran
}

func guestManager(nets ...GuestNet) *Manager {
	m := &Manager{logger: slog.Default()}
	m.SetGuestNets(func() []GuestNet { return nets })
	return m
}

func TestIPTablesRules(t *testing.T) {
	rules := iptablesRules([]GuestNet{{Name: "pnat", NAT: true, DHCP: true}, {Name: "vmbr0"}, {Name: "priv", DHCP: true}})
	for _, want := range []string{
		":WEBKVM-INPUT - [0:0]\n:WEBKVM-FORWARD - [0:0]\n",
		"-A WEBKVM-INPUT -i pnat -p udp --dport 67 -j ACCEPT\n",
		"-A WEBKVM-FORWARD -i pnat -j ACCEPT\n",
		"-A WEBKVM-FORWARD -o pnat -m conntrack --ctstate RELATED,ESTABLISHED,DNAT -j ACCEPT\n",
		"-A WEBKVM-FORWARD -i vmbr0 -o vmbr0 -j ACCEPT\n",
		"-A WEBKVM-INPUT -i priv -p udp --dport 67 -j ACCEPT\n",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("no %q in:\n%s", want, rules)
		}
	}
	// A bridge on the LAN and a private network have no way through the host.
	for _, not := range []string{"-i vmbr0 -p", "-i vmbr0 -j", "-i priv -j"} {
		if strings.Contains(rules, not) {
			t.Errorf("%q in:\n%s", not, rules)
		}
	}
}

func TestIPTablesJumpsOnce(t *testing.T) {
	there := false
	ran := fakeHost(t, func(cmd string) (string, bool) { return "", there || !strings.Contains(cmd, " -C ") })
	m := guestManager(GuestNet{Name: "pnat", NAT: true})
	m.letGuestsThrough()
	if !m.chainsOK || !slices.Contains(*ran, "iptables -w 5 -I INPUT 1 -j WEBKVM-INPUT") || !slices.Contains(*ran, "iptables -w 5 -I FORWARD 1 -j WEBKVM-FORWARD") {
		t.Errorf("ok %v, ran %v", m.chainsOK, *ran)
	}
	there, *ran = true, nil
	m.letGuestsThrough()
	if slices.ContainsFunc(*ran, func(c string) bool { return strings.Contains(c, " -I ") }) {
		t.Errorf("a second jump: %v", *ran)
	}
}

func TestRulesThere(t *testing.T) {
	var missing string
	fakeHost(t, func(cmd string) (string, bool) {
		if missing != "" && strings.Contains(cmd, missing) {
			return "Error: No such file or directory", false
		}
		return "", true
	})
	m := guestManager()
	m.letGuestsThrough()
	if !m.rulesThere() {
		t.Error("nothing was removed")
	}
	for _, missing = range []string{"nft list chain", "-C FORWARD"} {
		if m.rulesThere() {
			t.Errorf("did not see that %q is gone", missing)
		}
	}
	missing = ""
	if err := os.MkdirAll(firewalldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if m.rulesThere() {
		t.Error("did not see that there is firewalld now")
	}
}

func TestFirewalldZones(t *testing.T) {
	zonesNow := "public"
	ran := fakeHost(t, func(cmd string) (string, bool) {
		switch {
		case cmd == "firewall-cmd --get-zones":
			return zonesNow, true
		case strings.HasSuffix(cmd, "--list-interfaces"):
			return "", true
		}
		return "", true
	})
	dir := filepath.Join(firewalldDir, "zones")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("home.xml", `<zone><interface name="mine"/></zone>`)
	nets := []GuestNet{{Name: "pnat", NAT: true, DHCP: true}, {Name: "mine", NAT: true}, {Name: "priv", DHCP: true}, {Name: "vmbr0"}}
	m := guestManager(nets...)
	if err := m.applyFirewalld(nets); err != nil {
		t.Fatal(err)
	}
	read := func(zone string) string {
		data, err := os.ReadFile(filepath.Join(dir, zone+".xml"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := interfacesIn(read(natZone)); !slices.Equal(got, []string{"pnat"}) {
		t.Errorf("NAT zone: %v", got)
	}
	if got := interfacesIn(read(isolatedZone)); !slices.Equal(got, []string{"priv"}) {
		t.Errorf("isolated zone: %v", got)
	}
	if !strings.Contains(read(natZone), `target="ACCEPT"`) || !strings.Contains(read(natZone), "<reject/>") || strings.Contains(read(isolatedZone), "target=") {
		t.Errorf("zones:\n%s\n%s", read(natZone), read(isolatedZone))
	}
	if !slices.Contains(*ran, "firewall-cmd --reload") || !slices.Contains(*ran, "firewall-cmd --zone=webkvm --change-interface=pnat") {
		t.Errorf("ran %v", *ran)
	}

	// What the administrator adds stays, and nothing is done without a change.
	zonesNow = "public webkvm webkvm-isolated"
	put(natZone+".xml", strings.Replace(read(natZone), "</zone>", "  <service name=\"ntp\"/>\n</zone>", 1))
	*ran = nil
	if err := m.applyFirewalld(nets); err != nil || len(*ran) != 0 {
		t.Errorf("err %v, ran %v", err, *ran)
	}
	if err := m.applyFirewalld(append(nets, GuestNet{Name: "pnat2", NAT: true})); err != nil {
		t.Fatal(err)
	}
	if got := read(natZone); !strings.Contains(got, `name="ntp"`) || !slices.Equal(interfacesIn(got), []string{"pnat", "pnat2"}) {
		t.Errorf("NAT zone:\n%s", got)
	}
	if slices.Contains(*ran, "firewall-cmd --reload") {
		t.Errorf("a reload that was not needed: %v", *ran)
	}
}

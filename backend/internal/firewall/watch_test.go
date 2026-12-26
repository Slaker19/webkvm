package firewall

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestNetworksChanged(t *testing.T) {
	lan, nat, other := "192.0.2.0/24", "10.77.0.0/24", "198.51.100.0/24"
	for _, tc := range []struct {
		name     string
		had, now []string
		gone     int
		change   bool
		next     int
	}{
		{"nothing", []string{nat, lan}, []string{nat, lan}, 0, false, 0},
		{"the LAN came after the rules", []string{nat}, []string{nat, lan}, 0, true, 0},
		{"the first network", nil, []string{lan}, 0, true, 0},
		{"moved to another", []string{lan}, []string{other}, 0, true, 0},
		{"missing for a moment", []string{nat, lan}, []string{nat}, 0, false, 1},
		{"back", []string{nat, lan}, []string{nat, lan}, 1, false, 0},
		{"gone", []string{nat, lan}, []string{nat}, goneAfter - 1, true, 0},
		{"the last one gone", []string{lan}, nil, goneAfter - 1, true, 0},
	} {
		if change, next := networksChanged(tc.had, tc.now, tc.gone); change != tc.change || next != tc.next {
			t.Errorf("%s: %v %d, want %v %d", tc.name, change, next, tc.change, tc.next)
		}
	}
}

func TestBansAreInEveryRuleset(t *testing.T) {
	m := NewManager(NewStore(t.TempDir()), nil, 8080, slog.Default())
	soon := time.Now().Add(10 * time.Minute)
	m.SetBanProvider(func() []Ban {
		return []Ban{
			{IP: "203.0.113.7", Until: soon},
			{IP: "203.0.113.8", Until: soon, WebOnly: true},
			{IP: "203.0.113.9", Until: time.Now().Add(-time.Minute)},
			{IP: "2001:db8::1", Until: soon},
			{IP: "x; drop", Until: soon},
		}
	})
	rs := m.BuildRuleset()
	host, rest, _ := strings.Cut(rs, "set jail_blacklist_web {")
	web, _, _ := strings.Cut(rest, "}\n\t")
	if !strings.Contains(host, "elements = { 203.0.113.7 timeout 5") {
		t.Errorf("host set:\n%s", host)
	}
	if !strings.Contains(web, "203.0.113.8 timeout 5") || strings.Contains(web, "203.0.113.7") {
		t.Errorf("web set:\n%s", web)
	}
	for _, not := range []string{"203.0.113.9", "2001:db8", "x; drop"} {
		if strings.Contains(rs, not) {
			t.Errorf("%q is in the rules", not)
		}
	}
}

package api

import (
	"strings"
	"testing"

	"webkvm/internal/vzdump"
)

func TestParseNetPlan(t *testing.T) {
	for _, tc := range []struct {
		mode, ip, gw string
		want         vzdump.NetMode
		wantErr      bool
	}{
		{"", "", "", vzdump.NetKeep, false},
		{"keep", "", "", vzdump.NetKeep, false},
		{"dhcp", "", "", vzdump.NetDHCP, false},
		{"static", "192.168.1.50/24", "192.168.1.1", vzdump.NetStatic, false},
		{"static", "192.168.1.50", "", vzdump.NetStatic, true},
		{"static", "192.168.1.50/24", "nope", vzdump.NetStatic, true},
		{"bridge", "", "", "", true},
	} {
		plan, err := parseNetPlan(tc.mode, tc.ip, tc.gw)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("%q/%q: expected error", tc.mode, tc.ip)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: %v", tc.mode, err)
		}
		if plan.Mode != tc.want {
			t.Fatalf("%q: mode %q, want %q", tc.mode, plan.Mode, tc.want)
		}
	}
}

func TestNetPlanWarnsWhenTheRewriteWasNotPossible(t *testing.T) {
	warns := netPlanWarnings(vzdump.NetPlan{Mode: vzdump.NetDHCP}, vzdump.NetReport{Unsupported: "no /etc/network/interfaces"})
	if len(warns) != 1 || !strings.Contains(warns[0], "no se pudo cambiar la red") {
		t.Fatalf("warnings = %#v", warns)
	}
}

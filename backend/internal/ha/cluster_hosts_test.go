package ha

import (
	"net/netip"
	"strings"
	"testing"
)

func TestCorrectHostsContentReplacesLoopbackAndLinkLocal(t *testing.T) {
	in := "127.0.0.1 localhost\n::1 localhost ip6-localhost\n127.0.1.1 zz-livetest-ha5 zz-livetest-ha5\nfe80::1 zz-livetest-ha5\n192.168.1.10 other\n"
	ip := netip.MustParseAddr("192.168.1.254")
	out, changed := CorrectHostsContent(in, "zz-livetest-ha5", ip)
	if !changed {
		t.Fatal("expected a change")
	}
	if strings.Contains(out, "127.0.1.1 zz-livetest-ha5") || strings.Contains(out, "fe80::1 zz-livetest-ha5") {
		t.Fatalf("own hostname still mapped to loopback or link-local:\n%s", out)
	}
	if strings.Count(out, "192.168.1.254 zz-livetest-ha5") != 1 {
		t.Fatalf("want exactly one real-address line:\n%s", out)
	}
	if !strings.Contains(out, "192.168.1.10 other") || !strings.Contains(out, "127.0.0.1 localhost") {
		t.Fatalf("unrelated lines must be kept:\n%s", out)
	}
}

func TestCorrectHostsContentIsIdempotent(t *testing.T) {
	ip := netip.MustParseAddr("192.168.1.254")
	in := "127.0.0.1 localhost\n192.168.1.254 zz-livetest-ha5\n"
	out, changed := CorrectHostsContent(in, "zz-livetest-ha5", ip)
	if changed || out != in {
		t.Fatalf("already correct content must not change: changed=%v\n%s", changed, out)
	}
}

func TestCorrectHostsContentAppendsWhenMissing(t *testing.T) {
	ip := netip.MustParseAddr("192.168.1.254")
	out, changed := CorrectHostsContent("127.0.0.1 localhost\n", "zz-livetest-ha5", ip)
	if !changed || !strings.Contains(out, "192.168.1.254 zz-livetest-ha5") {
		t.Fatalf("missing mapping must be added: changed=%v\n%s", changed, out)
	}
}

func TestCorrectHostsContentRejectsUnsafeAddress(t *testing.T) {
	in := "127.0.1.1 zz-livetest-ha5\n"
	for _, ip := range []netip.Addr{{}, netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("fe80::1")} {
		out, changed := CorrectHostsContent(in, "zz-livetest-ha5", ip)
		if changed || out != in {
			t.Fatalf("unsafe address %v must leave content untouched", ip)
		}
	}
	if _, changed := CorrectHostsContent(in, "", netip.MustParseAddr("192.168.1.254")); changed {
		t.Fatal("empty hostname must not change content")
	}
}

func TestCloudInitHostsDropInExcludesUpdateEtcHosts(t *testing.T) {
	body := CloudInitHostsDropIn()
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == "- update_etc_hosts" {
			t.Fatal("module list must not run update_etc_hosts")
		}
	}
	for _, must := range []string{"set_hostname", "update_hostname", "ssh", "cloud_init_modules:"} {
		if !strings.Contains(body, must) {
			t.Fatalf("drop-in missing %q", must)
		}
	}
}

package ha

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

func TestPeerPCSDPortsAllReachable(t *testing.T) {
	var dialed []string
	env := ClusterEnv{DialCheck: func(_ context.Context, network, addr string) error {
		dialed = append(dialed, network+" "+addr)
		return nil
	}}
	nodes := []ClusterNode{{Name: "n1", Address: "192.168.1.252"}, {Name: "n2", Address: "192.168.1.253"}}
	ok, detail := peerPCSDPorts(context.Background(), env, nodes)
	if !ok {
		t.Fatalf("all reachable must pass: %s", detail)
	}
	want := net.JoinHostPort("192.168.1.253", pcsdDialPort)
	if !containsStr(dialed, "tcp "+want) {
		t.Fatalf("must dial TCP %s, dialed %v", want, dialed)
	}
	if !strings.Contains(detail, "UDP 5405") {
		t.Fatalf("detail must state the corosync limit: %q", detail)
	}
}

func TestPeerPCSDPortsNamesTheUnreachableNode(t *testing.T) {
	env := ClusterEnv{DialCheck: func(_ context.Context, _, addr string) error {
		if strings.HasPrefix(addr, "192.168.1.253:") {
			return errors.New("connection refused")
		}
		return nil
	}}
	nodes := []ClusterNode{{Name: "n1", Address: "192.168.1.252"}, {Name: "n2", Address: "192.168.1.253"}}
	ok, detail := peerPCSDPorts(context.Background(), env, nodes)
	if ok || !strings.Contains(detail, "n2") || strings.Contains(detail, "n1") {
		t.Fatalf("must fail naming only n2: ok=%v detail=%q", ok, detail)
	}
}

func TestPeerPCSDPortsMissingAddressFails(t *testing.T) {
	env := ClusterEnv{DialCheck: func(context.Context, string, string) error { return nil }}
	ok, detail := peerPCSDPorts(context.Background(), env, []ClusterNode{{Name: "n3"}})
	if ok || !strings.Contains(detail, "n3") {
		t.Fatalf("node without address must fail: ok=%v detail=%q", ok, detail)
	}
}

func TestValidatedPCSVersion(t *testing.T) {
	for _, v := range []string{"0.12.0.2", "0.12.1"} {
		if !validatedPCSVersion(v) {
			t.Fatalf("%s must be validated", v)
		}
	}
	for _, v := range []string{"0.11.8", "0.12.2", "0.10.0", ""} {
		if validatedPCSVersion(v) {
			t.Fatalf("%q must not be validated", v)
		}
	}
}

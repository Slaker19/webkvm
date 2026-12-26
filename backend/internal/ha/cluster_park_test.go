package ha

import (
	"context"
	"strings"
	"testing"
)

// Only the distro placeholder is parked, only on peers, and only when the
// managed SSH channel is available: a real cluster configuration on a member
// must never be touched.
func TestParkPeerPlaceholders(t *testing.T) {
	m := NewSetupManager(t.TempDir())
	env := ClusterEnv{
		Hostname: func() (string, error) { return "wk-a", nil },
	}
	configs := map[string]string{
		"wk-b": debianPlaceholderCorosyncConf,
		"wk-c": realCorosyncConf,
	}
	var ran []string
	env.RemoteRun = func(_ context.Context, host, cmd string) (string, error) {
		ran = append(ran, host+"|"+cmd)
		if strings.HasPrefix(cmd, "cat ") {
			return configs[host], nil
		}
		return "", nil
	}
	req := ClusterRequest{Nodes: []ClusterNode{
		{Name: "wk-a"}, {Name: "wk-b"}, {Name: "wk-c"},
	}}
	parked := m.parkPeerPlaceholders(context.Background(), env, req)
	if len(parked) != 1 || parked[0] != "wk-b" {
		t.Fatalf("parked = %v, want [wk-b]", parked)
	}
	for _, call := range ran {
		if strings.HasPrefix(call, "wk-a|") {
			t.Fatalf("the local node must not be touched: %s", call)
		}
		if strings.HasPrefix(call, "wk-c|") && strings.Contains(call, "mv ") {
			t.Fatalf("a real cluster configuration must never be moved: %s", call)
		}
	}
	// Without the channel nothing is attempted.
	env.RemoteRun = nil
	ran = nil
	if got := m.parkPeerPlaceholders(context.Background(), env, req); len(got) != 0 || len(ran) != 0 {
		t.Fatalf("without RemoteRun nothing should happen: %v %v", got, ran)
	}
}

func TestParkPeerLeftoverCIB(t *testing.T) {
	m := NewSetupManager(t.TempDir())
	cibs := map[string]string{
		"wk-b": packageLeftoverCIB,
		"wk-c": strings.Replace(packageLeftoverCIB, "<resources/>", `<resources><primitive id="ip"/></resources>`, 1),
	}
	moved := map[string]bool{}
	env := ClusterEnv{
		Hostname: func() (string, error) { return "wk-a", nil },
		RemoteRun: func(_ context.Context, host, cmd string) (string, error) {
			switch {
			case strings.Contains(cmd, "mv -n") && strings.Contains(cmd, "cib.xml"):
				moved[host] = true
			case strings.Contains(cmd, "cib.xml"):
				return cibs[host], nil
			}
			return "", nil // corosync.conf is already gone
		},
	}
	m.parkPeerPlaceholders(context.Background(), env, ClusterRequest{Nodes: []ClusterNode{{Name: "wk-a"}, {Name: "wk-b"}, {Name: "wk-c"}}})
	if !moved["wk-b"] || moved["wk-c"] || moved["wk-a"] {
		t.Fatalf("moved = %v", moved)
	}
}

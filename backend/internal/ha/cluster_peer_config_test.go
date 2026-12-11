package ha

import (
	"strings"
	"testing"
)

func TestPeerConfigFailure(t *testing.T) {
	req := ClusterRequest{Nodes: []ClusterNode{{Name: "u1"}, {Name: "u2"}}}
	code, guidance := peerConfigFailure("u2: The host seems to be in a cluster already, use --force", req)
	if code != "peers_have_cluster_config" || !strings.Contains(strings.Join(guidance, "\n"), "ssh u2") || !strings.Contains(strings.Join(guidance, "\n"), ".webkvm-backup") {
		t.Fatalf("code=%q guidance=%v", code, guidance)
	}
	code, _ = peerConfigFailure("connection refused", req)
	if code != "" {
		t.Fatalf("unrelated error classified as %s", code)
	}
}

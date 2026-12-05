package ha

import (
	"os"
	"testing"
)

func TestCorosyncConfClassification(t *testing.T) {
	defaultDebian := []byte("totem {\n	version: 2\n	cluster_name: debian\n}\nlogging {\n	to_stderr: yes\n}\n")
	realCluster := []byte("totem {\n	cluster_name: example-cluster\n}\nnodelist {\n	node {\n		ring0_addr: 10.0.0.1\n		name: n1\n	}\n}\n")
	noName := []byte("totem {\n	version: 2\n}\n")

	if corosyncConfIsCluster(defaultDebian) {
		t.Fatal("package default must not count as a cluster")
	}
	if !corosyncConfIsCluster(realCluster) {
		t.Fatal("a file with nodelist must count as a cluster")
	}
	if !corosyncConfHasClusterName(defaultDebian) || corosyncConfHasClusterName(noName) {
		t.Fatal("cluster_name detection is wrong")
	}
}

func TestCorosyncPlaceholderNodelistIsNotACluster(t *testing.T) {
	placeholder := []byte("totem {\n\tcluster_name: debian\n}\nnodelist {\n\tnode {\n\t\tname: node1\n\t\tring0_addr: 127.0.0.1\n\t}\n}\n")
	if corosyncConfIsCluster(placeholder) {
		t.Fatal("Debian placeholder nodelist (loopback only) must not count as a cluster")
	}
	dir := t.TempDir()
	p := dir + "/placeholder.conf"
	if err := os.WriteFile(p, placeholder, 0o600); err != nil {
		t.Fatal(err)
	}
	if !corosyncDefaultConfig(p) {
		t.Fatal("placeholder with cluster_name must be flagged as default config")
	}
	real := []byte("totem {\n\tcluster_name: example-cluster\n}\nnodelist {\n\tnode {\n\t\tname: n1\n\t\tring0_addr: 192.0.2.252\n\t}\n}\n")
	if !corosyncConfIsCluster(real) {
		t.Fatal("nodelist with a real address must count as a cluster")
	}
}

func TestCorosyncDefaultConfigNeedsNameWithoutNodelist(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := dir + "/" + name
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if !corosyncDefaultConfig(write("default.conf", "totem {\n\tcluster_name: debian\n}\n")) {
		t.Fatal("default config with cluster_name must be flagged")
	}
	if corosyncDefaultConfig(write("cluster.conf", "totem {\n\tcluster_name: x\n}\nnodelist {\n\tnode {\n\t\tring0_addr: 10.0.0.1\n\t}\n}\n")) {
		t.Fatal("a real cluster must not be flagged as default")
	}
	if corosyncDefaultConfig(write("noname.conf", "totem {\n\tversion: 2\n}\n")) {
		t.Fatal("no cluster_name means nothing to flag")
	}
	if corosyncDefaultConfig(dir + "/missing.conf") {
		t.Fatal("missing file must not be flagged")
	}
}

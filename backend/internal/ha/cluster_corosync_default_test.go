package ha

import (
	"os"
	"testing"
)

func TestCorosyncConfClassification(t *testing.T) {
	defaultDebian := []byte("totem {\n	version: 2\n	cluster_name: debian\n}\nlogging {\n	to_stderr: yes\n}\n")
	realCluster := []byte("totem {\n	cluster_name: zzlive\n}\nnodelist {\n	node {\n		ring0_addr: 10.0.0.1\n		name: n1\n	}\n}\n")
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

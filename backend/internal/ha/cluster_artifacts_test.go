package ha

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"webkvm/internal/sysutil"
)

// The Debian 13 corosync package ships this file, and the pacemaker package
// leaves an empty CIB after the installer starts and stops the unit. Neither
// describes a cluster, and counting them as artefacts made a fresh node report
// "degraded / partial_cluster_config", which blocked cluster formation.
const debianPlaceholderCorosyncConf = `# Please read the corosync.conf.5 manual page
totem {
	version: 2
	cluster_name: debian
	secauth: off
}
logging {
	fileline: off
	to_logfile: yes
}
quorum {
	provider: corosync_votequorum
}
`

const realCorosyncConf = `totem {
	version: 2
	cluster_name: webkvm-lab
}
nodelist {
	node {
		ring0_addr: 192.0.2.11
		nodeid: 1
	}
}
`

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCorosyncDefaultConfigDetection(t *testing.T) {
	dir := t.TempDir()
	if !corosyncDefaultConfig(writeFile(t, dir, "placeholder.conf", debianPlaceholderCorosyncConf)) {
		t.Fatal("the package placeholder should be recognised")
	}
	if corosyncDefaultConfig(writeFile(t, dir, "real.conf", realCorosyncConf)) {
		t.Fatal("a corosync.conf with a real nodelist is not a placeholder")
	}
	// A hostname ring address is treated as real (fail closed).
	if corosyncDefaultConfig(writeFile(t, dir, "host.conf",
		"nodelist {\n node {\n  ring0_addr: node1\n }\n}\ncluster_name: x\n")) {
		t.Fatal("hostname nodelist must not be downgraded")
	}
	if corosyncDefaultConfig(filepath.Join(dir, "absent.conf")) {
		t.Fatal("a missing file is not a placeholder")
	}
}

func TestCIBDescribesCluster(t *testing.T) {
	dir := t.TempDir()
	empty := writeFile(t, dir, "empty.xml", `<cib><configuration><crm_config>`)
	if empty == "" { // unreachable, keeps the helper honest
		t.Fatal("no path")
	}
	if cibDescribesCluster(empty) {
		t.Fatal("an empty CIB does not describe a cluster")
	}
	_ = empty
	full := writeFile(t, dir, "full.xml",
		`<cib><configuration><nodes><node id="1" uname="wk-d1"/></nodes></configuration></cib>`)
	if !cibDescribesCluster(full) {
		t.Fatal("a CIB with nodes describes a cluster")
	}
}

// End to end: a fresh Debian 13 node (placeholder corosync.conf, empty CIB,
// units stopped, pcs not configured) must read as absent so the wizard can
// form a cluster instead of answering action_not_allowed.
func TestProbeIgnoresDistroDefaults(t *testing.T) {
	dir := t.TempDir()
	env := ClusterEnv{
		CorosyncConf: writeFile(t, dir, "etc/corosync/corosync.conf", debianPlaceholderCorosyncConf),
		CIBPath: writeFile(t, dir, "var/lib/pacemaker/cib/cib.xml",
			`<cib><configuration><nodes><node id="1" uname="wk-d1"/></nodes></configuration></cib>`),
		Hostname: func() (string, error) { return "wk-d1", nil },
		Runner: &sysutil.MockCommandRunner{Handler: func(context.Context, string, ...string) ([]byte, error) {
			return []byte("inactive\n"), nil
		}},
	}
	pm := PacemakerStatus{State: StateNotConfigured}
	view := ProbeClusterState(context.Background(), env, ClusterStateProbeOptions{Pacemaker: &pm})
	if view.State != ClusterStateAbsent {
		t.Fatalf("state = %s with reasons %v, want absent", view.State, view.Reasons)
	}
	for _, a := range view.AllowedActions {
		if a == ActionFormCluster || a == "form_cluster" {
			return
		}
	}
	t.Fatalf("forming a cluster must be allowed on a fresh node; got %v", view.AllowedActions)
}

func TestParkCorosyncPlaceholder(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "corosync.conf", debianPlaceholderCorosyncConf)
	backup, err := parkCorosyncPlaceholder(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the placeholder must be moved away")
	}
	data, err := os.ReadFile(backup)
	if err != nil || string(data) != debianPlaceholderCorosyncConf {
		t.Fatal("the backup must keep the original contents")
	}
	// A real cluster configuration is never moved.
	real := writeFile(t, dir, "real.conf", realCorosyncConf)
	if _, err := parkCorosyncPlaceholder(real); err == nil {
		t.Fatal("a real corosync.conf must not be parked")
	}
}

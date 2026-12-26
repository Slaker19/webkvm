package ha

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

const packageLeftoverCIB = `<cib crm_feature_set="3.20.0" have-quorum="1" dc-uuid="1">
  <configuration>
    <crm_config><cluster_property_set id="cib-bootstrap-options"><nvpair id="x" name="cluster-name" value="debian"/></cluster_property_set></crm_config>
    <nodes><node id="1" uname="node1"/></nodes>
    <resources/>
    <constraints/>
  </configuration>
</cib>`

func TestCIBPackageLeftover(t *testing.T) {
	for name, tc := range map[string]struct {
		cib  string
		want bool
	}{
		"first start of the package": {packageLeftoverCIB, true},
		"no node yet":                {`<cib><configuration><crm_config/><nodes/><resources/><constraints/></configuration></cib>`, true},
		"two nodes":                  {strings.Replace(packageLeftoverCIB, `<node id="1" uname="node1"/>`, `<node id="1" uname="a"/><node id="2" uname="b"/>`, 1), false},
		"a resource":                 {strings.Replace(packageLeftoverCIB, `<resources/>`, `<resources><primitive id="ip"/></resources>`, 1), false},
		"a constraint":               {strings.Replace(packageLeftoverCIB, `<constraints/>`, `<constraints><rsc_location id="l"/></constraints>`, 1), false},
		"fencing topology":           {strings.Replace(packageLeftoverCIB, `<constraints/>`, `<constraints/><fencing-topology><fencing-level id="f"/></fencing-topology>`, 1), false},
		"truncated":                  {packageLeftoverCIB[:200], false},
		"not a CIB":                  {`<domain/>`, false},
		"empty":                      {``, false},
	} {
		if got := cibPackageLeftover([]byte(tc.cib)); got != tc.want {
			t.Errorf("%s: leftover = %v, want %v", name, got, tc.want)
		}
	}
}

func TestParkPackageLeftovers(t *testing.T) {
	setup := func(t *testing.T, corosync, cib string) (string, string) {
		dir := t.TempDir()
		conf := filepath.Join(dir, "corosync.conf")
		if corosync != "" {
			writeFile(t, dir, "corosync.conf", corosync)
		}
		writeFile(t, dir, "cib.xml.sig", "sum")
		return conf, writeFile(t, dir, "cib.xml", cib)
	}
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }

	conf, cib := setup(t, debianPlaceholderCorosyncConf, packageLeftoverCIB)
	if got := ParkPackageLeftovers(conf, cib); len(got) != 2 || exists(conf) || exists(cib) || exists(cib+".sig") || !exists(cib+".webkvm-backup.sig") {
		t.Fatalf("parked = %v", got)
	}
	// The authentication step already moved corosync.conf.
	conf, cib = setup(t, "", packageLeftoverCIB)
	if got := ParkPackageLeftovers(conf, cib); len(got) != 1 || exists(cib) {
		t.Fatalf("parked = %v", got)
	}
	// A real cluster keeps everything, even with a CIB that looks empty.
	conf, cib = setup(t, realCorosyncConf, packageLeftoverCIB)
	if got := ParkPackageLeftovers(conf, cib); len(got) != 0 || !exists(conf) || !exists(cib) {
		t.Fatalf("a real cluster was touched: %v", got)
	}
	// And so does a CIB with something in it.
	conf, cib = setup(t, "", strings.Replace(packageLeftoverCIB, "<resources/>", `<resources><primitive id="ip"/></resources>`, 1))
	if got := ParkPackageLeftovers(conf, cib); len(got) != 0 || !exists(cib) {
		t.Fatalf("a used CIB was touched: %v", got)
	}
}

func TestClusterExistsIgnoresThePackageCIB(t *testing.T) {
	dir := t.TempDir()
	env := ClusterEnv{
		CorosyncConf: filepath.Join(dir, "corosync.conf"), CIBPath: writeFile(t, dir, "cib.xml", packageLeftoverCIB),
		Runner: &sysutil.MockCommandRunner{Handler: func(context.Context, string, ...string) ([]byte, error) { return []byte("inactive\n"), nil }},
	}
	if got := env.ClusterExists(context.Background()); len(got) != 0 {
		t.Fatalf("reasons = %v", got)
	}
	writeFile(t, dir, "cib.xml", strings.Replace(packageLeftoverCIB, "<resources/>", `<resources><primitive id="ip"/></resources>`, 1))
	if got := env.ClusterExists(context.Background()); len(got) != 1 {
		t.Fatalf("a used CIB must still block: %v", got)
	}
}

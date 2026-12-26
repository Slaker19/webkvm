package ha

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"regexp"
	"time"
)

// CodeCorosyncDefaultConfig: corosync.conf still carries the package
// placeholder (cluster_name and a nodelist whose only addresses are loopback).
// Debian 13 and Ubuntu ship this on first install. Nothing in it describes a
// cluster, but its cluster_name makes pcsd answer known_hosts_change without
// saving.
const CodeCorosyncDefaultConfig = "corosync_default_config"

var (
	corosyncNodelistRE    = regexp.MustCompile(`(?m)^\s*nodelist\s*\{`)
	corosyncClusterNameRE = regexp.MustCompile(`(?m)^\s*cluster_name\s*:`)
	corosyncRing0RE       = regexp.MustCompile(`(?m)^\s*ring\d+_addr\s*:\s*(\S+)`)
)

// corosyncConfIsCluster reports whether a corosync.conf describes a real
// cluster: a nodelist with at least one non-loopback ring address. The package
// placeholder (ring0_addr 127.0.0.1) does not count. Hostnames are treated as
// real (fail closed).
func corosyncConfIsCluster(data []byte) bool {
	if !corosyncNodelistRE.Match(data) {
		return false
	}
	for _, m := range corosyncRing0RE.FindAllSubmatch(data, -1) {
		addr, err := netip.ParseAddr(string(m[1]))
		if err != nil || !addr.IsLoopback() {
			return true
		}
	}
	return false
}

// corosyncConfHasClusterName reports whether the file sets cluster_name.
func corosyncConfHasClusterName(data []byte) bool {
	return corosyncClusterNameRE.Match(data)
}

// corosyncDefaultConfig reports a corosync.conf that is not a cluster but sets
// cluster_name, the state that breaks pcsd known-hosts persistence.
func corosyncDefaultConfig(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return !corosyncConfIsCluster(data) && corosyncConfHasClusterName(data)
}

// cibNodesRE matches a CIB node definition. A CIB with none describes no
// cluster: the pacemaker package writes an empty one when the unit is started
// and stopped during installation, and counting it as an artefact left fresh
// nodes stuck in "degraded".
var cibNodesRE = regexp.MustCompile(`(?m)<node\b`)

// cibDescribesCluster reports whether the CIB lists at least one node.
func cibDescribesCluster(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return cibNodesRE.Match(data)
}

// cibPackageLeftover reports whether a CIB is what Pacemaker writes when the
// distro package starts it once with the placeholder corosync.conf: at most
// one node and nothing configured. Anything it cannot read is not a leftover.
func cibPackageLeftover(data []byte) bool {
	type anyChild struct {
		XMLName xml.Name
	}
	type section struct {
		Children []anyChild `xml:",any"`
	}
	var cib struct {
		XMLName       xml.Name `xml:"cib"`
		Configuration *struct {
			CrmConfig struct{} `xml:"crm_config"`
			Nodes     section  `xml:"nodes"`
			Resources section  `xml:"resources"`
			// Constraints, fencing topology, ACLs, tags, alerts, defaults...
			Others []section `xml:",any"`
		} `xml:"configuration"`
	}
	if xml.Unmarshal(data, &cib) != nil || cib.Configuration == nil {
		return false
	}
	c := cib.Configuration
	if len(c.Nodes.Children) > 1 || len(c.Resources.Children) > 0 {
		return false
	}
	for _, o := range c.Others {
		if len(o.Children) > 0 {
			return false
		}
	}
	return true
}

func cibFileIsLeftover(path string) bool {
	data, err := os.ReadFile(path)
	return err == nil && cibPackageLeftover(data)
}

// ParkPackageLeftovers moves aside the placeholder corosync.conf of the distro
// package and the empty CIB its first start leaves: pcs takes either of them
// for an existing cluster. With a corosync.conf that describes a real cluster,
// or that cannot be read, nothing is touched. The caller makes sure Pacemaker
// is stopped. It returns the backup paths.
func ParkPackageLeftovers(corosyncConf, cibPath string) []string {
	var parked []string
	switch _, err := os.Stat(corosyncConf); {
	case err == nil:
		backup, perr := parkCorosyncPlaceholder(corosyncConf)
		if perr != nil {
			return nil
		}
		parked = append(parked, backup)
	case !errors.Is(err, fs.ErrNotExist):
		return nil
	}
	if cibPath != "" && cibFileIsLeftover(cibPath) {
		if backup, err := parkFile(cibPath); err == nil {
			parked = append(parked, backup)
			// Its digest: Pacemaker rejects one without the other.
			_ = os.Rename(cibPath+".sig", backup+".sig")
		}
	}
	return parked
}

// CorosyncPlaceholderBackupSuffix is appended to the package placeholder when
// WebKVM parks it. The original contents are preserved for the operator.
const CorosyncPlaceholderBackupSuffix = ".webkvm-backup"

// parkCorosyncPlaceholder moves the package placeholder aside so pcsd can save
// known-hosts again, returning the backup path. It refuses anything that
// describes a real cluster.
func parkCorosyncPlaceholder(path string) (string, error) {
	if !corosyncDefaultConfig(path) {
		return "", fmt.Errorf("%s does not hold the package placeholder", path)
	}
	return parkFile(path)
}

func parkFile(path string) (string, error) {
	backup := path + CorosyncPlaceholderBackupSuffix
	if _, err := os.Stat(backup); err == nil {
		backup = fmt.Sprintf("%s.%d", backup, time.Now().Unix())
	}
	if err := os.Rename(path, backup); err != nil {
		return "", err
	}
	return backup, nil
}

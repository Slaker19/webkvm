package ha

import (
	"fmt"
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
	backup := path + CorosyncPlaceholderBackupSuffix
	if _, err := os.Stat(backup); err == nil {
		backup = fmt.Sprintf("%s.%d", backup, time.Now().Unix())
	}
	if err := os.Rename(path, backup); err != nil {
		return "", err
	}
	return backup, nil
}

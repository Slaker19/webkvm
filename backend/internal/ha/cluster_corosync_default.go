package ha

import (
	"os"
	"regexp"
)

// CodeCorosyncDefaultConfig: corosync.conf exists but declares no nodelist.
// That is the package default on Debian and Ubuntu. It is not a cluster, but
// its cluster_name makes pcsd answer known_hosts_change without saving.
const CodeCorosyncDefaultConfig = "corosync_default_config"

var (
	corosyncNodelistRE    = regexp.MustCompile(`(?m)^\s*nodelist\s*\{`)
	corosyncClusterNameRE = regexp.MustCompile(`(?m)^\s*cluster_name\s*:`)
)

// corosyncConfIsCluster reports whether a corosync.conf describes a cluster
// (it declares a nodelist). The package default has none.
func corosyncConfIsCluster(data []byte) bool {
	return corosyncNodelistRE.Match(data)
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

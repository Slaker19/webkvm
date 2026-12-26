package ha

import "strings"

func peerConfigFailure(output string, req ClusterRequest) (string, []string) {
	if !strings.Contains(strings.ToLower(output), "the host seems to be in a cluster already") {
		return "", nil
	}
	guidance := []string{"Inspect each node; move the file only after confirming it is the distribution placeholder. Never destroy a real cluster without operator approval."}
	for _, node := range req.Nodes {
		guidance = append(guidance,
			"ssh "+node.Name+" 'sudo cat /etc/corosync/corosync.conf; sudo pcs status'",
			"ssh "+node.Name+" 'sudo mv -n /etc/corosync/corosync.conf /etc/corosync/corosync.conf.webkvm-backup' # only if confirmed placeholder",
			"ssh "+node.Name+" 'sudo mv -n /var/lib/pacemaker/cib/cib.xml /var/lib/pacemaker/cib/cib.xml.webkvm-backup' # only if it lists no resources and one node at most",
			"ssh "+node.Name+" 'sudo pcs cluster destroy' # only if real cluster and destruction explicitly approved",
		)
	}
	return "peers_have_cluster_config", guidance
}

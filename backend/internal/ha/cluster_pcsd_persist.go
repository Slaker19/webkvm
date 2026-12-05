package ha

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// CodePCSDKnownHostsNotPersisted: pcsd answered 200 to known_hosts_change but
// the entry is not in known-hosts afterwards. Seen with pcs 0.12 when the
// default corosync.conf carries a cluster_name and pcsd tries to publish to
// nodes it does not know: the request succeeds and nothing is saved.
const CodePCSDKnownHostsNotPersisted = "pcsd_known_hosts_not_persisted"

// verifyKnownHostsPersisted re-reads the pcsd known-hosts file and checks that
// every token WebKVM just registered is stored with the same token and
// destination. It never includes token values in its error text.
func verifyKnownHostsPersisted(path string, entries []PCSDKnownHost) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return newCodedError(CodePCSDKnownHostsNotPersisted,
			"pcsd answered OK but known-hosts was not written; check that corosync.conf has no default cluster_name on this node")
	}
	if err != nil {
		return newCodedError(CodePCSDKnownHostsNotPersisted, "pcsd known-hosts could not be re-read after the change")
	}
	var kh struct {
		KnownHosts map[string]struct {
			Token    string `json:"token"`
			DestList []struct {
				Addr string `json:"addr"`
				Port int    `json:"port"`
			} `json:"dest_list"`
		} `json:"known_hosts"`
	}
	if json.Unmarshal(data, &kh) != nil || kh.KnownHosts == nil {
		return newCodedError(CodePCSDKnownHostsNotPersisted, "pcsd known-hosts is malformed after the change")
	}
	for _, e := range entries {
		got, ok := kh.KnownHosts[e.Name]
		if !ok {
			return newCodedError(CodePCSDKnownHostsNotPersisted,
				fmt.Sprintf("known-hosts has no entry for %s after pcsd answered OK", e.Name))
		}
		if got.Token != e.Token {
			return newCodedError(CodePCSDKnownHostsNotPersisted,
				fmt.Sprintf("known-hosts entry for %s holds a different token than the one registered", e.Name))
		}
		found := false
		for _, d := range got.DestList {
			if d.Addr == e.Addr && d.Port == e.Port {
				found = true
				break
			}
		}
		if !found {
			return newCodedError(CodePCSDKnownHostsNotPersisted,
				fmt.Sprintf("known-hosts entry for %s has no destination %s:%d", e.Name, e.Addr, e.Port))
		}
	}
	return nil
}

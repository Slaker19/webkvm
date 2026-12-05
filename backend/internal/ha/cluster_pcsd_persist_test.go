package ha

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// persistKnownHosts applies known_hosts_add to khPath the way standalone pcsd
// saves it: existing entries are kept, added names are set, removed names are
// dropped. It is a no-op when khPath is empty.
func (p *labPCSD) persistKnownHosts(raw string) error {
	if p.khPath == "" {
		return nil
	}
	var change struct {
		Add    map[string]json.RawMessage `json:"known_hosts_add"`
		Remove []string                   `json:"known_hosts_remove"`
	}
	if err := json.Unmarshal([]byte(raw), &change); err != nil {
		return err
	}
	doc := map[string]any{}
	if data, err := os.ReadFile(p.khPath); err == nil {
		if err := json.Unmarshal(data, &doc); err != nil {
			return err
		}
	}
	hosts, _ := doc["known_hosts"].(map[string]any)
	if hosts == nil {
		hosts = map[string]any{}
	}
	for name, v := range change.Add {
		var entry any
		if err := json.Unmarshal(v, &entry); err != nil {
			return err
		}
		hosts[name] = entry
	}
	for _, name := range change.Remove {
		delete(hosts, name)
	}
	doc["known_hosts"] = hosts
	out, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(p.khPath, out, 0o600)
}

var _ = 0

func TestVerifyKnownHostsPersisted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "known-hosts")
	entries := []PCSDKnownHost{{Name: "node2", Token: "tok-2-secret-value-0000000000000000", Addr: "10.0.0.2", Port: 2224}}

	// File absent: pcsd said OK but nothing was written.
	err := verifyKnownHostsPersisted(path, entries)
	if codedErrorCode(err, "") != CodePCSDKnownHostsNotPersisted {
		t.Fatalf("missing file: want %s, got %v", CodePCSDKnownHostsNotPersisted, err)
	}

	write := func(body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write(`{"known_hosts":{"other":{"token":"x","dest_list":[]}}}`)
	if codedErrorCode(verifyKnownHostsPersisted(path, entries), "") != CodePCSDKnownHostsNotPersisted {
		t.Fatal("missing entry must fail")
	}

	write(`{"known_hosts":{"node2":{"token":"different","dest_list":[{"addr":"10.0.0.2","port":2224}]}}}`)
	err = verifyKnownHostsPersisted(path, entries)
	if codedErrorCode(err, "") != CodePCSDKnownHostsNotPersisted {
		t.Fatal("different token must fail")
	}
	if strings.Contains(err.Error(), "tok-2-secret") {
		t.Fatalf("error leaks token material: %v", err)
	}

	write(`{"known_hosts":{"node2":{"token":"tok-2-secret-value-0000000000000000","dest_list":[{"addr":"10.0.0.9","port":2224}]}}}`)
	if codedErrorCode(verifyKnownHostsPersisted(path, entries), "") != CodePCSDKnownHostsNotPersisted {
		t.Fatal("wrong destination must fail")
	}

	write(`{"known_hosts":{"node2":{"token":"tok-2-secret-value-0000000000000000","dest_list":[{"addr":"10.0.0.2","port":2224}]}}}`)
	if err := verifyKnownHostsPersisted(path, entries); err != nil {
		t.Fatalf("correct entry must pass: %v", err)
	}
}

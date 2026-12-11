package api

import "testing"

// The directory lands in a shell command on the node, so only plain absolute
// paths are accepted.
func TestValidateRemoteDir(t *testing.T) {
	for _, good := range []string{"", "  ", "/var/tmp", "/mnt/bigdisk/webkvm"} {
		if err := validateRemoteDir(good); err != nil {
			t.Errorf("%q should be accepted: %v", good, err)
		}
	}
	for _, bad := range []string{"var/tmp", "/var/tmp/../etc", "/var/tmp/", "/var//tmp", "/tmp/$(id)"} {
		if err := validateRemoteDir(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

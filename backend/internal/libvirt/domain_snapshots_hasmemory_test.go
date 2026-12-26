package libvirt

import (
	"testing"

	"libvirt.org/go/libvirt"
)

func TestSnapshotHasMemory(t *testing.T) {
	cases := []struct {
		name string
		xml  string
		want bool
	}{
		{"no memory element", "<domainsnapshot><state>shutoff</state></domainsnapshot>", false},
		{"disk-only reports snapshot=no", "<domainsnapshot><state>disk-snapshot</state>\n  <memory snapshot='no'/>\n</domainsnapshot>", false},
		{"double-quoted no", `<domainsnapshot><memory snapshot="no"/></domainsnapshot>`, false},
		{"internal", "<domainsnapshot><memory snapshot='internal'/></domainsnapshot>", true},
		{"external with file", "<domainsnapshot><memory snapshot='external' file='/x.mem'/></domainsnapshot>", true},
		{"double-quoted internal", `<domainsnapshot><memory snapshot="internal"/></domainsnapshot>`, true},
	}
	for _, c := range cases {
		if got := snapshotHasMemory(c.xml); got != c.want {
			t.Errorf("%s: snapshotHasMemory = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCheckSnapshotRevertState(t *testing.T) {
	if err := checkSnapshotRevertState(false, libvirt.DOMAIN_SHUTOFF); err != nil {
		t.Fatalf("disk-only revert with VM off: %v", err)
	}
	if err := checkSnapshotRevertState(true, libvirt.DOMAIN_RUNNING); err != nil {
		t.Fatalf("memory revert with VM running: %v", err)
	}
	if err := checkSnapshotRevertState(false, libvirt.DOMAIN_RUNNING); err == nil {
		t.Fatal("disk-only revert with VM running must be refused")
	}
}

func TestRevertNameTaken(t *testing.T) {
	const taken = "unsupported configuration: external snapshot file for disk vda already exists and is not a block device: /pool/web.1798138234"
	for _, c := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{libvirt.Error{Code: libvirt.ERR_CONFIG_UNSUPPORTED, Message: taken}, true},
		{libvirt.Error{Code: libvirt.ERR_CONFIG_UNSUPPORTED, Message: "revert to external snapshot not supported yet"}, false},
	} {
		if got := revertNameTaken(c.err); got != c.want {
			t.Errorf("%v: %v", c.err, got)
		}
	}
}

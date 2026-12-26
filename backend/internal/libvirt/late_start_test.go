package libvirt

import (
	"reflect"
	"testing"
)

func TestBridgesOf(t *testing.T) {
	desc := `<domain><devices>
<disk type='file'><source file='/x/bridge=.qcow2'/></disk>
<interface type='bridge'><mac address='52:54:00:00:00:01'/><source bridge='vmbr1'/></interface>
<interface type='bridge'><source portid='1' bridge="incusbr0"/></interface>
<interface type='network'><source network='default'/></interface>
</devices></domain>`
	if got, want := bridgesOf(desc), []string{"vmbr1", "incusbr0"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := bridgesOf(`<domain/>`); got != nil {
		t.Errorf("got %v", got)
	}
}

func TestHostUptime(t *testing.T) {
	if hostUptime() <= 0 {
		t.Error("no uptime")
	}
}

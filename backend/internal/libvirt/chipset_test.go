package libvirt

import (
	"strings"
	"testing"
)

const q35XML = `<domain><os><type arch='x86_64' machine='pc-q35-10.2'>hvm</type></os><devices>
    <controller type='pci' index='0' model='pcie-root'/>
    <controller type='pci' index='1' model='pcie-root-port'>
      <address type='pci' domain='0x0000' bus='0x00' slot='0x02' function='0x0'/>
    </controller>
    <controller type='sata' index='0'>
      <address type='pci' domain='0x0000' bus='0x00' slot='0x1f' function='0x2'/>
    </controller>
    <disk type='file'><target dev='sda' bus='sata'/><address type='drive' controller='0' bus='0' target='0' unit='0'/></disk>
    <hostdev mode='subsystem' type='pci'><source><address domain='0x0000' bus='0x06' slot='0x02' function='0x0'/></source></hostdev>
    <sound model='ich9'>
      <address type='pci' domain='0x0000' bus='0x00' slot='0x1b' function='0x0'/>
    </sound>
    <watchdog model='itco' action='reset'/>
</devices></domain>`

// The bus of q35 made libvirt refuse the change to i440fx, always.
func TestSetChipsetMovesDevicesToTheNewBus(t *testing.T) {
	got := setChipset(q35XML, "i440fx")
	for _, gone := range []string{"pcie-root", "type='pci' domain", "itco", "q35"} {
		if strings.Contains(got, gone) {
			t.Errorf("%q stays in:\n%s", gone, got)
		}
	}
	for _, kept := range []string{"machine='pc'", "type='sata'", "type='drive'", "<address domain='0x0000' bus='0x06'", "<hostdev"} {
		if !strings.Contains(got, kept) {
			t.Errorf("%q is lost in:\n%s", kept, got)
		}
	}
	if setChipset(q35XML, "q35") != q35XML {
		t.Error("the same chipset must change nothing")
	}
}

// libvirt adds the address inside <sound>, and only the closed form was found.
func TestSoundWithAddressIsFound(t *testing.T) {
	if got := soundRE.ReplaceAllString(q35XML, ""); strings.Contains(got, "sound") || !strings.Contains(got, "<watchdog") {
		t.Fatal(got)
	}
	if got := soundRE.ReplaceAllString("<sound model='ac97'/>\n<audio id='1'/>", ""); got != "<audio id='1'/>" {
		t.Fatal(got)
	}
}

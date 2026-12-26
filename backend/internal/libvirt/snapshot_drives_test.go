package libvirt

import (
	"strings"
	"testing"
)

const revertedSnapshot = `<domainsnapshot>
  <name>s1</name>
  <disks>
    <disk name='vda' snapshot='external' type='file'>
      <driver type='qcow2'/>
      <source file='/vms/web.1798193772'/>
    </disk>
    <disk name='sda' snapshot='external' type='file'>
      <driver type='qcow2'/>
      <source file='/isos/a&amp;b.1798193772'/>
    </disk>
    <disk name='sdb' snapshot='no'/>
  </disks>
  <domain type='kvm'>
    <devices>
      <disk type='file' device='disk'>
        <driver name='qemu' type='qcow2'/>
        <source file='/vms/web.qcow2'/>
        <target dev='vda' bus='virtio'/>
      </disk>
      <disk type='file' device='cdrom'>
        <driver name='qemu' type='raw'/>
        <source file='/isos/a&amp;b.iso'/>
        <target dev='sda' bus='sata'/>
        <readonly/>
      </disk>
      <disk type='file' device='cdrom'>
        <target dev='sdb' bus='sata'/>
        <readonly/>
      </disk>
    </devices>
  </domain>
  <revertDisks>
    <disk name='vda' snapshot='external' type='file'>
      <driver type='qcow2'/>
      <source file='/vms/web.1798193773'/>
    </disk>
    <disk name='sda' snapshot='external' type='file'>
      <driver type='qcow2'/>
      <source file='/isos/a&amp;b.1798193773'/>
    </disk>
  </revertDisks>
</domainsnapshot>`

func TestDriveLayers(t *testing.T) {
	drives, err := parseDriveLayers(revertedSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(drives) != 1 || drives["sda"].image != "/isos/a&b.iso" || strings.Join(drives["sda"].layers, " ") != "/isos/a&b.1798193772 /isos/a&b.1798193773" {
		t.Fatalf("drives: %+v", drives)
	}

	clean := drives.removedFrom(revertedSnapshot)
	if strings.Count(clean, "<disk name='sda' snapshot='no'/>") != 2 || strings.Contains(clean, "/isos/a&amp;b.17981") {
		t.Errorf("the drive is still in the snapshot:\n%s", clean)
	}
	// Its own disk, and the definition that it keeps, do not change.
	for _, keep := range []string{"/vms/web.1798193772", "/vms/web.1798193773", "<source file='/isos/a&amp;b.iso'/>"} {
		if !strings.Contains(clean, keep) {
			t.Errorf("%s is gone:\n%s", keep, clean)
		}
	}
	if left, err := parseDriveLayers(clean); err != nil || len(left) != 0 {
		t.Errorf("a second time: %v %v", left, err)
	}

	domain := func(format, image string) string {
		return `<domain><devices>
    <disk type='file' device='disk'>
      <driver name='qemu' type='qcow2'/>
      <source file='/vms/web.1798193773'/>
      <target dev='vda' bus='virtio'/>
    </disk>
    <disk type='file' device='cdrom'>
      <driver name='qemu' type='` + format + `'/>
      <source file='` + image + `'/>
      <target dev='sda' bus='sata'/>
      <readonly/>
    </disk>
  </devices></domain>`
	}
	if got, want := drives.putBack(domain("qcow2", "/isos/a&amp;b.1798193773")), domain("raw", "/isos/a&amp;b.iso"); got != want {
		t.Errorf("domain:\n%s", got)
	}
	// The user has put another image in the drive since.
	if other := domain("raw", "/isos/other.iso"); drives.putBack(other) != other {
		t.Error("the image that the user chose is replaced")
	}
}

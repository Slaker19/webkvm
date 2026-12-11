package pve

import (
	"testing"

	"webkvm/internal/libvirt"
)

// The generated XML is untrusted input to the importer: it is built from
// values that came out of a remote host. This test runs it through the same
// sanitiser the import path uses, so a mapping change that produces something
// the importer would refuse fails here instead of at restore time.
func TestGeneratedXMLPassesImporterSanitizer(t *testing.T) {
	c, err := ParseConfig(104, realConfig())
	if err != nil {
		t.Fatal(err)
	}
	disks := []DiskFile{{Bus: "sata", Key: "sata0", Path: "/opt/webkvm/pools/webkvm-disks/fygoos.qcow2"}}
	xmlStr, err := c.DomainXML(XMLOpts{
		Name:    "FygoOS",
		Disks:   disks,
		Network: "default",
		KeepMAC: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{disks[0].Path: true}
	out, err := libvirt.SanitizeDomainXML(xmlStr, libvirt.DomainPolicy{AllowedDiskFiles: allowed})
	if err != nil {
		t.Fatalf("importer would refuse the generated XML: %v\n%s", err, xmlStr)
	}
	if out == "" {
		t.Fatal("sanitiser returned empty XML")
	}
}

// Same check for the narrower configuration of a small Linux guest: no UEFI,
// no CD-ROM, one virtio disk, one NIC, guest agent.
func TestGeneratedXMLPassesImporterSanitizerMinimal(t *testing.T) {
	c, err := ParseConfig(111, map[string]string{
		"name":    "small",
		"cores":   "1",
		"memory":  "1024",
		"boot":    "order=virtio0",
		"agent":   "1",
		"virtio0": "nvme0:111/vm-111-disk-0.qcow2,size=8G",
		"net0":    "virtio=AA:BB:CC:DD:EE:FF,bridge=vmbr0,tag=20",
	})
	if err != nil {
		t.Fatal(err)
	}
	disks := []DiskFile{{Bus: "virtio", Key: "virtio0", Path: "/opt/webkvm/pools/webkvm-disks/small.qcow2"}}
	xmlStr, err := c.DomainXML(XMLOpts{Name: "small", Disks: disks, Network: "default"})
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{disks[0].Path: true}
	if _, err := libvirt.SanitizeDomainXML(xmlStr, libvirt.DomainPolicy{AllowedDiskFiles: allowed}); err != nil {
		t.Fatalf("importer would refuse the generated XML: %v\n%s", err, xmlStr)
	}
}

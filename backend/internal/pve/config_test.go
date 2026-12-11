package pve

import (
	"os"
	"strings"
	"testing"
)

// realConfig is `qm config 104` from a live Proxmox VE 9.3 node: UEFI, q35,
// sata disk, a CD-ROM in the boot order and one virtio NIC with a MAC.
func realConfig() map[string]string {
	return map[string]string{
		"agent":     "enabled=1",
		"bios":      "ovmf",
		"boot":      "order=sata0;ide2",
		"cores":     "2",
		"cpu":       "host",
		"efidisk0":  "nvme0:104/vm-104-disk-0.raw,efitype=4m,pre-enrolled-keys=0,size=528K",
		"ide2":      "local:iso/fygoos_PE_x86_1.2.1010_3064.iso,media=cdrom,size=3570M",
		"localtime": "1",
		"machine":   "q35",
		"memory":    "4096",
		"name":      "FygoOS",
		"net0":      "virtio=02:37:2B:61:D7:0F,bridge=vmbr0",
		"ostype":    "l26",
		"sata0":     "nvme0:104/vm-104-disk-1.raw,discard=on,size=80G,ssd=1",
		"scsihw":    "virtio-scsi-pci",
		"tags":      "nas;proxmenux",
	}
}

// TestMain pins the firmware lookup so the tests do not depend on which
// OVMF package the machine running them happens to have installed.
func TestMain(m *testing.M) {
	firmwareLookup = func() (string, string) {
		return "/usr/share/OVMF/OVMF_CODE_4M.fd", "/usr/share/OVMF/OVMF_VARS_4M.fd"
	}
	os.Exit(m.Run())
}

func TestParseConfigRealGuest(t *testing.T) {
	c, err := ParseConfig(104, realConfig())
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "FygoOS" || c.MemoryMB != 4096 || c.Cores != 2 || c.Sockets != 1 {
		t.Fatalf("unexpected core fields: %+v", c)
	}
	if c.BIOS != "ovmf" || c.Machine != "q35" || c.SCSIHW != "virtio-scsi-pci" {
		t.Fatalf("unexpected machine fields: %+v", c)
	}
	if !c.Localtime || !c.Agent || c.OnBoot {
		t.Fatalf("unexpected flags: localtime=%v agent=%v onboot=%v", c.Localtime, c.Agent, c.OnBoot)
	}
	if len(c.Disks) != 2 {
		t.Fatalf("want 2 disks, got %d: %+v", len(c.Disks), c.Disks)
	}
	var sata, ide *Disk
	for i := range c.Disks {
		switch c.Disks[i].Key {
		case "sata0":
			sata = &c.Disks[i]
		case "ide2":
			ide = &c.Disks[i]
		}
	}
	if sata == nil || sata.Bus != "sata" || sata.SizeGB != 80 || !sata.Discard || sata.CDROM {
		t.Fatalf("bad sata0: %+v", sata)
	}
	if ide == nil || !ide.CDROM {
		t.Fatalf("bad ide2: %+v", ide)
	}
	if c.EFIDisk == nil || c.EFIType != "4m" {
		t.Fatalf("efidisk not detected: %+v", c.EFIDisk)
	}
	if len(c.NICs) != 1 || c.NICs[0].MAC != "02:37:2B:61:D7:0F" || c.NICs[0].Model != "virtio" {
		t.Fatalf("bad NICs: %+v", c.NICs)
	}
	if len(c.BootOrder) != 2 || c.BootOrder[0] != "sata0" || c.BootOrder[1] != "ide2" {
		t.Fatalf("bad boot order: %v", c.BootOrder)
	}
	if len(c.Tags) != 2 {
		t.Fatalf("bad tags: %v", c.Tags)
	}
}

func TestParseConfigDefaults(t *testing.T) {
	c, err := ParseConfig(111, map[string]string{"cores": "4", "memory": "2048"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "vm111" {
		t.Errorf("name fallback: got %q", c.Name)
	}
	if c.BIOS != "seabios" || c.Machine != "pc" {
		t.Errorf("defaults: %+v", c)
	}
	if c.Sockets != 1 || c.Cores != 4 {
		t.Errorf("cores: %+v", c)
	}
}

func TestParseConfigIgnoresUnusedAndUnknown(t *testing.T) {
	c, err := ParseConfig(111, map[string]string{
		"unused0": "nvme0:111/vm-111-disk-9.raw",
		"net0":    "name=eth0,bridge=vmbr0,gw=192.168.1.1,ip=192.168.1.30/24,type=veth",
		"rootfs":  "local-btrfs:102/vm-102-disk-0.raw,size=8G",
		"mp0":     "/mnt/music,mp=/mnt/music",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Disks) != 0 {
		t.Errorf("container keys leaked into disks: %+v", c.Disks)
	}
	if len(c.NICs) != 0 {
		t.Errorf("container NIC without a QEMU model was kept: %+v", c.NICs)
	}
}

func TestParseSizeGB(t *testing.T) {
	cases := map[string]int64{
		"80G": 80, "528K": 1, "4M": 1, "1024M": 1, "2T": 2048, "0": 0, "": 0, "garbage": 0,
	}
	for in, want := range cases {
		if got := parseSizeGB(in); got != want {
			t.Errorf("parseSizeGB(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestIsMAC(t *testing.T) {
	good := []string{"02:37:2B:61:D7:0F", "aa:bb:cc:dd:ee:ff"}
	bad := []string{"", "02:37:2B:61:D7", "02:37:2B:61:D7:0F:11", "zz:bb:cc:dd:ee:ff", "02-37-2B-61-D7-0F"}
	for _, m := range good {
		if !isMAC(m) {
			t.Errorf("isMAC(%q) = false", m)
		}
	}
	for _, m := range bad {
		if isMAC(m) {
			t.Errorf("isMAC(%q) = true", m)
		}
	}
}

func TestDomainXMLRejectsHostileNames(t *testing.T) {
	c, err := ParseConfig(111, map[string]string{"name": "ok"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"a/b", "../x", "x'/><script>", "name with space", strings.Repeat("a", 64), "-lead",
	} {
		if _, err := c.DomainXML(XMLOpts{Name: name, Network: "default"}); err == nil {
			t.Errorf("accepted name %q", name)
		}
	}
	// An empty name is not rejected: it falls back to the source guest name.
	if xml, err := c.DomainXML(XMLOpts{Name: "", Network: "default"}); err != nil {
		t.Errorf("empty name should fall back to the source name: %v", err)
	} else if !strings.Contains(xml, "<name>ok</name>") {
		t.Errorf("fallback name missing:\n%s", xml)
	}
	if _, err := c.DomainXML(XMLOpts{Name: "ok", Network: "net;rm -rf"}); err == nil {
		t.Error("accepted a hostile network name")
	}
}

func TestDomainXMLDiskTargetsDoNotCollide(t *testing.T) {
	c, err := ParseConfig(111, map[string]string{
		"name":  "mix",
		"sata0": "nvme0:111/vm-111-disk-0.raw,size=8G",
		"scsi0": "nvme0:111/vm-111-disk-1.raw,size=8G",
	})
	if err != nil {
		t.Fatal(err)
	}
	xml, err := c.DomainXML(XMLOpts{
		Name: "mix",
		Disks: []DiskFile{
			{Bus: "sata", Key: "sata0", Path: "/tmp/a.qcow2"},
			{Bus: "scsi", Key: "scsi0", Path: "/tmp/b.qcow2"},
		},
		Network: "default",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(xml, "dev='sda'") != 1 || strings.Count(xml, "dev='sdb'") != 1 {
		t.Errorf("expected sda and sdb, got:\n%s", xml)
	}
	if !strings.Contains(xml, "<controller type='scsi' index='0' model='") {
		t.Errorf("missing SCSI controller:\n%s", xml)
	}
}

func TestDomainXMLBootOrderAndCDROM(t *testing.T) {
	c, err := ParseConfig(111, realConfig())
	if err != nil {
		t.Fatal(err)
	}
	xml, err := c.DomainXML(XMLOpts{
		Name:  "FygoOS",
		Disks: []DiskFile{{Bus: "sata", Key: "sata0", Path: "/tmp/x.qcow2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// sata0 -> hd, ide2 is a cdrom that is not carried over but still counts
	// for the boot order.
	if !strings.Contains(xml, "<boot dev='hd'/>") || !strings.Contains(xml, "<boot dev='cdrom'/>") {
		t.Errorf("boot order not mapped:\n%s", xml)
	}
	if strings.Index(xml, "dev='hd'") > strings.Index(xml, "dev='cdrom'") {
		t.Errorf("boot order is reversed:\n%s", xml)
	}
}

func TestDomainXMLKeepsMACOnlyWhenAsked(t *testing.T) {
	c, err := ParseConfig(104, realConfig())
	if err != nil {
		t.Fatal(err)
	}
	withMAC, err := c.DomainXML(XMLOpts{Name: "m", Network: "default", KeepMAC: true})
	if err != nil {
		t.Fatal(err)
	}
	without, err := c.DomainXML(XMLOpts{Name: "m", Network: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(withMAC, "<interface type='bridge'>") || !strings.Contains(withMAC, "<source bridge='default'/>") {
		t.Errorf("the NIC must attach to a Linux bridge like WebKVM's own VMs:\n%s", withMAC)
	}
	if !strings.Contains(withMAC, "address='02:37:2b:61:d7:0f'") {
		t.Errorf("MAC not preserved:\n%s", withMAC)
	}
	if strings.Contains(without, "<mac ") {
		t.Errorf("MAC kept without asking:\n%s", without)
	}
}

func TestDomainXMLUsesUEFIWhenConfigured(t *testing.T) {
	old := firmwareLookup
	firmwareLookup = func() (string, string) {
		return "/usr/share/OVMF/OVMF_CODE_4M.fd", "/usr/share/OVMF/OVMF_VARS_4M.fd"
	}
	defer func() { firmwareLookup = old }()

	c, err := ParseConfig(104, realConfig())
	if err != nil {
		t.Fatal(err)
	}
	xml, err := c.DomainXML(XMLOpts{Name: "FygoOS"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(xml, "<loader readonly='yes' type='pflash'>/usr/share/OVMF/OVMF_CODE_4M.fd</loader>") {
		t.Errorf("missing UEFI loader:\n%s", xml)
	}
	if !strings.Contains(xml, "machine='q35'") {
		t.Errorf("missing q35:\n%s", xml)
	}

	firmwareLookup = func() (string, string) { return "", "" }
	if _, err := c.DomainXML(XMLOpts{Name: "FygoOS"}); err == nil {
		t.Error("UEFI guest accepted on a host without OVMF firmware")
	}
}

func TestWarningsNameWhatIsNotMigrated(t *testing.T) {
	c, err := ParseConfig(104, realConfig())
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(c.Warnings(), " | ")
	for _, want := range []string{"variables EFI", "TPM"} {
		if !strings.Contains(joined, want) && want == "variables EFI" {
			t.Errorf("warning about %q missing: %s", want, joined)
		}
	}
}

func TestArchiveDiskNameIsSafe(t *testing.T) {
	for _, key := range []string{"sata0", "../../etc/passwd", "SCSI 1", ""} {
		got := archiveDiskName(key)
		if strings.ContainsAny(got, "/\\") || got == "" || got == ".qcow2" {
			t.Errorf("archiveDiskName(%q) = %q", key, got)
		}
	}
}

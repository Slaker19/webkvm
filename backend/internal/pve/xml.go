package pve

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// nameRE is the set of characters libvirt and the WebKVM importer accept for
// a domain name. Anything else is rejected before it reaches the XML.
var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// DiskFile is one disk the engine has already placed in the archive. Path is
// only used for its basename: the importer rewrites every <source file> to the
// path it extracts to.
type DiskFile struct {
	Bus      string // sata, scsi, virtio, ide
	Key      string // original Proxmox key, used to order and label
	Path     string // archive-side path
	Format   string // qcow2
	CDROM    bool
	ReadOnly bool
}

// XMLOpts are the destination-side choices that cannot come from Proxmox.
type XMLOpts struct {
	Name    string
	Disks   []DiskFile
	Network string // WebKVM network name
	KeepMAC bool
}

// DomainXML renders the configuration as libvirt domain XML.
//
// The result is untrusted input to the importer: it is generated from values
// that came out of a remote host, so every value is validated and escaped here
// and the importer sanitises the whole document again.
func (c Config) DomainXML(opts XMLOpts) (string, error) {
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = c.Name
	}
	if !nameRE.MatchString(name) {
		return "", fmt.Errorf("invalid guest name %q", name)
	}
	if opts.Network != "" && !nameRE.MatchString(opts.Network) {
		return "", fmt.Errorf("invalid network name %q", opts.Network)
	}
	machine := strings.ToLower(strings.TrimSpace(c.Machine))
	switch {
	case strings.HasPrefix(machine, "q35"):
		machine = "q35"
	case strings.HasPrefix(machine, "pc"), machine == "":
		machine = "pc"
	default:
		machine = "pc"
	}

	memKiB := c.MemoryMB * 1024
	vcpus := c.Cores * c.Sockets
	if vcpus < 1 {
		vcpus = 1
	}

	var b strings.Builder
	b.WriteString("<domain type='kvm'>\n")
	fmt.Fprintf(&b, "  <name>%s</name>\n", escText(name))
	if d := strings.TrimSpace(c.Description); d != "" {
		fmt.Fprintf(&b, "  <description>%s</description>\n", escText(truncate(d, 2000)))
	}
	fmt.Fprintf(&b, "  <memory unit='KiB'>%d</memory>\n", memKiB)
	fmt.Fprintf(&b, "  <currentMemory unit='KiB'>%d</currentMemory>\n", memKiB)
	fmt.Fprintf(&b, "  <vcpu placement='static'>%d</vcpu>\n", vcpus)

	b.WriteString("  <os>\n")
	fmt.Fprintf(&b, "    <type arch='x86_64' machine='%s'>hvm</type>\n", machine)
	if strings.EqualFold(c.BIOS, "ovmf") {
		code, varsTpl := firmwareLookup()
		if code == "" {
			return "", errors.New("this guest uses UEFI (bios: ovmf) but no OVMF firmware was found on this host")
		}
		fmt.Fprintf(&b, "    <loader readonly='yes' type='pflash'>%s</loader>\n", escText(code))
		// The importer clears the path and lets libvirt allocate the file:
		// the template is what selects 4M vars, and the guest gets fresh
		// variables. The EFI variable contents are NOT migrated.
		fmt.Fprintf(&b, "    <nvram template='%s'>/var/lib/libvirt/qemu/nvram/%s_VARS.fd</nvram>\n", escText(varsTpl), escText(name))
	}
	for _, dev := range bootDevices(c, opts.Disks) {
		fmt.Fprintf(&b, "    <boot dev='%s'/>\n", dev)
	}
	b.WriteString("  </os>\n")

	b.WriteString("  <features>\n    <acpi/>\n    <apic/>\n  </features>\n")
	b.WriteString("  <cpu mode='host-passthrough' check='none'/>\n")
	if c.Localtime {
		b.WriteString("  <clock offset='localtime'/>\n")
	} else {
		b.WriteString("  <clock offset='utc'/>\n")
	}

	b.WriteString("  <devices>\n")
	if err := writeDisks(&b, c, opts); err != nil {
		return "", err
	}
	if hasBus(c, opts.Disks, "scsi") {
		fmt.Fprintf(&b, "    <controller type='scsi' index='0' model='%s'/>\n", scsiControllerModel(c.SCSIHW))
	}
	for _, nic := range c.NICs {
		if opts.Network == "" {
			break
		}
		// WebKVM networks are Linux bridges (br0, br-docker…), and its own
		// domain XML always attaches NICs with type='bridge'. Emitting a
		// libvirt <network> here attached the guest to something that does not
		// exist and the VM refused to start.
		b.WriteString("    <interface type='bridge'>\n")
		fmt.Fprintf(&b, "      <source bridge='%s'/>\n", escAttr(opts.Network))
		fmt.Fprintf(&b, "      <model type='%s'/>\n", nicModel(nic.Model))
		if nic.VLAN > 0 && nic.VLAN <= 4094 {
			fmt.Fprintf(&b, "      <vlan>\n        <tag id='%d'/>\n      </vlan>\n", nic.VLAN)
		}
		if opts.KeepMAC && isMAC(nic.MAC) {
			fmt.Fprintf(&b, "      <mac address='%s'/>\n", escAttr(strings.ToLower(nic.MAC)))
		}
		b.WriteString("    </interface>\n")
	}
	if c.Agent {
		b.WriteString("    <channel type='unix'>\n      <target type='virtio' name='org.qemu.guest_agent.0'/>\n    </channel>\n")
	}
	b.WriteString("    <serial type='pty'>\n      <target port='0'/>\n    </serial>\n")
	b.WriteString("    <console type='pty'>\n      <target type='serial' port='0'/>\n    </console>\n")
	b.WriteString("    <graphics type='vnc' port='-1' autoport='yes'/>\n")
	fmt.Fprintf(&b, "    <video>\n      <model type='%s'/>\n    </video>\n", videoModel(c.VGA))
	if c.TPMVersion != "" {
		b.WriteString("    <tpm model='tpm-crb'>\n      <backend type='emulator' version='2.0'/>\n    </tpm>\n")
	}
	b.WriteString("  </devices>\n</domain>\n")
	return b.String(), nil
}

func writeDisks(b *strings.Builder, c Config, opts XMLOpts) error {
	// Allocate a target device per prefix so a guest with sata0 and scsi0 at
	// the same time cannot collide on sda (both use the sd prefix).
	next := map[string]int{}
	for _, d := range opts.Disks {
		if d.CDROM {
			continue
		}
		if d.Path == "" {
			return fmt.Errorf("disk %s has no source file", d.Key)
		}
		bus := strings.ToLower(d.Bus)
		prefix, ok := busPrefix[bus]
		if !ok {
			return fmt.Errorf("disk bus %q is not supported", d.Bus)
		}
		dev := prefix + diskLetter(next[prefix])
		next[prefix]++
		format := d.Format
		if format == "" {
			format = "qcow2"
		}
		b.WriteString("    <disk type='file' device='disk'>\n")
		fmt.Fprintf(b, "      <driver name='qemu' type='%s'/>\n", escAttr(format))
		fmt.Fprintf(b, "      <source file='%s'/>\n", escAttr(d.Path))
		fmt.Fprintf(b, "      <target dev='%s' bus='%s'/>\n", dev, bus)
		if d.ReadOnly {
			b.WriteString("      <readonly/>\n")
		}
		b.WriteString("    </disk>\n")
	}
	return nil
}

var busPrefix = map[string]string{"sata": "sd", "scsi": "sd", "virtio": "vd", "ide": "hd"}

// diskLetter returns a, b, ... z, aa, ab for a zero-based disk index.
func diskLetter(i int) string {
	if i < 26 {
		return string(rune('a' + i))
	}
	return "a" + string(rune('a'+i-26))
}

func hasBus(c Config, disks []DiskFile, bus string) bool {
	for _, d := range disks {
		if strings.EqualFold(d.Bus, bus) && !d.CDROM {
			return true
		}
	}
	return false
}

func scsiControllerModel(scsihw string) string {
	switch strings.ToLower(strings.TrimSpace(scsihw)) {
	case "virtio-scsi-pci", "virtio-scsi-single", "virtio-scsi":
		return "virtio-scsi"
	case "megasas", "megasas-gen2":
		return "megasas"
	default:
		return "lsilogic"
	}
}

func nicModel(m string) string {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "e1000", "e1000e", "rtl8139", "vmxnet3", "ne2k_pci", "pcnet":
		return strings.ToLower(strings.TrimSpace(m))
	default:
		return "virtio"
	}
}

func videoModel(vga string) string {
	t := strings.ToLower(strings.TrimSpace(vga))
	if v, ok := strings.CutPrefix(t, "type="); ok {
		t = v
	}
	if t != "" && strings.Contains(t, ",") {
		t = strings.SplitN(t, ",", 2)[0]
	}
	switch t {
	case "virtio", "qxl", "cirrus", "vmvga", "none":
		if t == "none" {
			return "vga"
		}
		return t
	default:
		return "vga"
	}
}

// bootDevices maps the Proxmox boot order (device keys such as sata0;ide2) to
// libvirt boot device kinds, deduplicated and in order.
func bootDevices(c Config, disks []DiskFile) []string {
	cdrom := map[string]bool{}
	for _, d := range disks {
		if d.CDROM {
			cdrom[strings.ToLower(d.Key)] = true
		}
	}
	for _, d := range c.Disks {
		if d.CDROM {
			cdrom[strings.ToLower(d.Key)] = true
		}
	}
	var out []string
	seen := map[string]bool{}
	add := func(kind string) {
		if kind == "" || seen[kind] {
			return
		}
		seen[kind] = true
		out = append(out, kind)
	}
	for _, dev := range c.BootOrder {
		key := strings.ToLower(strings.TrimSpace(dev))
		switch {
		case key == "network" || strings.HasPrefix(key, "net"):
			add("network")
		case cdrom[key]:
			add("cdrom")
		case strings.HasPrefix(key, "sata"), strings.HasPrefix(key, "scsi"),
			strings.HasPrefix(key, "virtio"), strings.HasPrefix(key, "ide"):
			add("hd")
		}
	}
	if len(out) == 0 {
		add("hd")
	}
	return out
}

// firmwareLookup is a variable so tests can pin the firmware paths instead of
// depending on what the machine running them has installed.
var firmwareLookup = ovmfFiles

// ovmfFiles returns the UEFI code and vars-template paths on this host, or ""
// when no firmware is installed. Kept in step with the paths libvirt accepts
// (the importer only allows firmware under /usr/share).
func ovmfFiles() (code, varsTpl string) {
	candidates := [][2]string{
		{"/usr/share/OVMF/OVMF_CODE_4M.fd", "/usr/share/OVMF/OVMF_VARS_4M.fd"},
		{"/usr/share/edk2-ovmf/x64/OVMF_CODE.4m.fd", "/usr/share/edk2-ovmf/x64/OVMF_VARS.4m.fd"},
		{"/usr/share/OVMF/OVMF_CODE.fd", "/usr/share/OVMF/OVMF_VARS.fd"},
		{"/usr/share/edk2/ovmf/OVMF_CODE.fd", "/usr/share/edk2/ovmf/OVMF_VARS.fd"},
		{"/usr/share/qemu/ovmf-x86_64-code.bin", "/usr/share/qemu/ovmf-x86_64-vars.bin"},
	}
	for _, c := range candidates {
		if fileExists(c[0]) && fileExists(c[1]) {
			return c[0], c[1]
		}
	}
	for _, c := range candidates {
		if fileExists(c[0]) {
			return c[0], c[1]
		}
	}
	return "", ""
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// Warnings lists the parts of the source guest this migration cannot carry
// over. They are returned to the caller and shown to the operator.
func (c Config) Warnings() []string {
	var w []string
	if c.EFIDisk != nil {
		w = append(w, "La VM usa UEFI: se importa el firmware, pero las variables EFI (y el arranque seguro configurado) no se migran.")
	}
	if c.TPMVersion != "" {
		w = append(w, "La VM tiene TPM: se crea un TPM 2.0 vacío. El estado anterior (BitLocker, claves selladas) no se migra.")
	}
	if len(c.NICs) > 1 {
		w = append(w, fmt.Sprintf("La VM tiene %d interfaces de red: todas se conectan a la misma red de destino.", len(c.NICs)))
	}
	if c.Agent {
		w = append(w, "Se añade el canal del agente invitado; si el agente no está instalado, el invitado lo ignora.")
	}
	return w
}

func escText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func escAttr(s string) string {
	return strings.NewReplacer(
		"&", "&amp;", "<", "&lt;", ">", "&gt;", "'", "&apos;", `"`, "&quot;",
		"\n", "&#10;", "\r", "&#13;", "\t", "&#9;",
	).Replace(s)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// archiveDiskName is the entry name inside the tar for a converted disk. The
// importer renames it anyway, so it only has to be unique and free of path
// separators.
func archiveDiskName(key string) string {
	base := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, strings.ToLower(key))
	if base == "" {
		base = "disk"
	}
	return filepath.Base(base) + ".qcow2"
}

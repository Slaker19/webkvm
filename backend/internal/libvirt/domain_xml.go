package libvirt

import (
	"encoding/xml"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"webkvm/internal/hostcaps"
	"webkvm/internal/models"
)

const (
	nvramDir = "/var/lib/libvirt/qemu/nvram"
)

var (
	ovmfCode         string
	ovmfCodeSecboot  string
	ovmfVarsTemplate string
	// ovmfVarsSecboot has the keys of Microsoft, without which Secure Boot
	// checks nothing. A distribution without that file uses the other one.
	ovmfVarsSecboot string
)

func init() {
	ovmfCode, ovmfCodeSecboot, ovmfVarsTemplate, ovmfVarsSecboot = resolveOVMFFiles(fileExists)
}

// bootDeviceAttr maps the API boot order ("disk"|"cdrom"|"network") to the
// libvirt <boot dev='…'/> value. Empty/invalid keeps the disk default.
func bootDeviceAttr(order string) string {
	switch order {
	case "cdrom":
		return "<boot dev='cdrom'/>"
	case "network":
		return "<boot dev='network'/>"
	default:
		return "<boot dev='hd'/>"
	}
}

// createBootXML returns the <boot> elements of a new domain. With install
// media the CD follows the disk: a blank disk cannot boot, so the installer
// starts, and once installed the VM boots the disk without ejecting the ISO.
// An explicit CD-first order is only kept when the disk already has contents.
func createBootXML(order string, installCD, blankDisk bool) string {
	if installCD && (order == "" || order == "disk" || (order == "cdrom" && blankDisk)) {
		return "<boot dev='hd'/><boot dev='cdrom'/>"
	}
	return bootDeviceAttr(order)
}

var bootDevRE = regexp.MustCompile(`<boot dev='[^']*'/>\s*`)

// replaceBootXML leaves boot as the only <boot dev> of the domain. Domains
// may list several devices, and libvirt rejects a repeated one.
func replaceBootXML(xmlDesc, boot string) string {
	xmlDesc = bootDevRE.ReplaceAllString(xmlDesc, "")
	return strings.Replace(xmlDesc, "</os>", "  "+boot+"\n  </os>", 1)
}

// bootDeviceToAPI maps a libvirt <boot dev='…'/> value back to the API
// boot order exposed to clients.
func bootDeviceToAPI(dev string) string {
	switch dev {
	case "cdrom":
		return "cdrom"
	case "network":
		return "network"
	default:
		return "disk"
	}
}

// bootOrderFromXML extracts the <boot dev='…'/> value from a domain XML
// descriptor (absent element → "disk").
func bootOrderFromXML(xmlDesc string) string {
	if m := regexp.MustCompile(`<boot dev='([^']*)'/>`).FindStringSubmatch(xmlDesc); len(m) > 1 {
		return bootDeviceToAPI(m[1])
	}
	return "disk"
}

func resolveOVMFFiles(exists func(string) bool) (code, codeSecboot, varsTpl, varsSecboot string) {
	// ZimaOS ships QEMU's split EDK2 images. The 64-bit firmware uses
	// the i386 variables template, as specified by 60-edk2-x86_64.json.
	const codePath = "/usr/share/qemu/edk2-x86_64-code.fd"
	const varsPath = "/usr/share/qemu/edk2-i386-vars.fd"
	if zimaHost() && exists(codePath) && exists(varsPath) {
		return codePath, "/usr/share/qemu/edk2-x86_64-secure-code-win11.fd", varsPath, varsPath
	}
	candidates := []struct {
		code, codeSecboot, varsTpl, varsSecboot string
	}{
		// Ubuntu 24.04+ / 26.04 / Debian 13
		{
			code:        "/usr/share/OVMF/OVMF_CODE_4M.fd",
			codeSecboot: "/usr/share/OVMF/OVMF_CODE_4M.ms.fd",
			varsTpl:     "/usr/share/OVMF/OVMF_VARS_4M.fd",
			varsSecboot: "/usr/share/OVMF/OVMF_VARS_4M.ms.fd",
		},
		// Arch Linux / edk2-ovmf
		{
			code:        "/usr/share/edk2-ovmf/x64/OVMF_CODE.4m.fd",
			codeSecboot: "/usr/share/edk2-ovmf/x64/OVMF_CODE.secboot.4m.fd",
			varsTpl:     "/usr/share/edk2-ovmf/x64/OVMF_VARS.4m.fd",
		},
		// Fedora / RHEL / CentOS Stream (standard edk2-ovmf)
		{
			code:        "/usr/share/OVMF/OVMF_CODE.fd",
			codeSecboot: "/usr/share/OVMF/OVMF_CODE.secboot.fd",
			varsTpl:     "/usr/share/OVMF/OVMF_VARS.fd",
			varsSecboot: "/usr/share/OVMF/OVMF_VARS.secboot.fd",
		},
		// Fedora / RHEL alternative location
		{
			code:        "/usr/share/edk2/ovmf/OVMF_CODE.fd",
			codeSecboot: "/usr/share/edk2/ovmf/OVMF_CODE.secboot.fd",
			varsTpl:     "/usr/share/edk2/ovmf/OVMF_VARS.fd",
			varsSecboot: "/usr/share/edk2/ovmf/OVMF_VARS.secboot.fd",
		},
		// openSUSE / SLES / generic fallback
		{
			code:        "/usr/share/qemu/ovmf-x86_64-code.bin",
			codeSecboot: "/usr/share/qemu/ovmf-x86_64-code.bin",
			varsTpl:     "/usr/share/qemu/ovmf-x86_64-vars.bin",
		},
	}
	// Without any, libvirt reports the missing path of the first one.
	found := candidates[0]
	for i := len(candidates) - 1; i >= 0; i-- {
		if c := candidates[i]; exists(c.code) && (exists(c.varsTpl) || !exists(found.varsTpl)) {
			found = c
		}
	}
	if found.varsSecboot == "" || !exists(found.varsSecboot) {
		found.varsSecboot = found.varsTpl
	}
	return found.code, found.codeSecboot, found.varsTpl, found.varsSecboot
}

// tpmBackendVersionRE reads the version back off an existing
// <tpm><backend type='emulator' version='...'/></tpm> — used both when
// reporting a domain's current TPM version and, in UpdateDomain, when only
// the version changes and the model/backend need regenerating together.
var tpmBackendVersionRE = regexp.MustCompile(`<backend\s+type=['"]emulator['"]\s+version=['"]([^'"]+)['"]`)

// tpmBlockRE/tpmBlockWithTrailingWSRE match a domain's whole <tpm>...</tpm>
// element, used both to replace it (version change) and to remove it
// (disable). MUST carry the (?s) flag: Go's regexp "." does not match a
// newline by default, and the real element libvirt reports always spans
// several lines (e.g. "<tpm model='tpm-tis'>\n  <backend .../>\n</tpm>") —
// confirmed live: without (?s) neither MatchString nor ReplaceAllString
// ever matched the real multi-line XML at all, so a version change or a
// "disable TPM" request silently did nothing.
var (
	tpmBlockRE               = regexp.MustCompile(`(?s)<tpm\b[^>]*>.*?</tpm>`)
	tpmBlockWithTrailingWSRE = regexp.MustCompile(`(?s)<tpm\b[^>]*>.*?</tpm>\s*`)
)

// watchdogI6300esbRE matches only OUR explicit watchdog device, never the
// <watchdog model='itco'> libvirt auto-injects into every q35 domain's XML
// regardless of request (the ICH9 southbridge's intrinsic TCO watchdog —
// confirmed live: it appears even on a domain that never asked for any
// watchdog at all). Two <watchdog> elements coexist fine in the same
// domain (confirmed live: libvirt accepts it and QEMU boots with both).
//
// Must match BOTH shapes the element can take: self-closing right after
// CreateDomain writes it fresh (<watchdog .../>), and open/close with an
// <address> child once libvirt assigns it a PCI address — confirmed live
// this happens on the very first define/start, even while the domain is
// shut off again afterward (the persistent config keeps the assigned
// address). (?s) so "." spans the newline before that child.
var watchdogI6300esbRE = regexp.MustCompile(`(?s)<watchdog\b[^>]*model=['"]i6300esb['"][^>]*(?:/>|>.*?</watchdog>)\s*`)

// tpmModelAndVersion maps the requested TPM version ("1.2"/"2.0", or nil
// for the historical default) to the libvirt <tpm model='...'> value and
// the <backend version='...'> it pairs with.
func tpmModelAndVersion(reqVersion *string) (model, version string) {
	if reqVersion != nil && *reqVersion == "1.2" {
		return "tpm-tis", "1.2"
	}
	return "tpm-crb", "2.0"
}

func (c *Connector) spiceUnavailable() bool {
	if !c.isRemote() {
		caps := hostcaps.Get()
		return caps.Parsed && !caps.SPICESupported
	}
	desc, err := c.conn.GetDomainCapabilities("", "", "", "kvm", 0)
	return err == nil && graphicsXMLLacksSPICE(desc)
}

func graphicsXMLLacksSPICE(desc string) bool {
	var caps struct {
		Graphics struct {
			Supported string `xml:"supported,attr"`
			Enums     []struct {
				Name   string   `xml:"name,attr"`
				Values []string `xml:"value"`
			} `xml:"enum"`
		} `xml:"devices>graphics"`
	}
	if err := xml.Unmarshal([]byte(desc), &caps); err != nil {
		return false
	}
	for _, enum := range caps.Graphics.Enums {
		if enum.Name == "type" && len(enum.Values) > 0 {
			for _, value := range enum.Values {
				if value == "spice" {
					return false
				}
			}
			return true
		}
	}
	return caps.Graphics.Supported == "no"
}

func resolveGraphicsType(requested string, spiceUnavailable bool) (resolved string, fellBack bool) {
	gType := strings.ToLower(strings.TrimSpace(requested))
	if gType == "" {
		gType = "both"
	}
	if spiceUnavailable && (gType == "both" || gType == "spice") {
		return "vnc", requested != ""
	}
	return gType, false
}

// buildOSFeaturesXML renders the <os> and <features> blocks of a domain
// created by WebKVM (split out of CreateDomain so tests can assemble the real
// generated XML).
func buildOSFeaturesXML(name, firmware, chipset, machine, boot string, secureBoot, kvmHidden bool) (osXML, featuresXML string) {
	kvmHiddenXML := ""
	if kvmHidden {
		kvmHiddenXML = "\n    <kvm>\n      <hidden state='on'/>\n    </kvm>"
	}
	if firmware == "uefi" && chipset == "q35" {
		smmStr := ""
		if secureBoot {
			smmStr = "\n    <smm state='on'/>"
		}
		osXML = fmt.Sprintf(`<os>
    <type arch='x86_64' machine='q35'>hvm</type>
    %s
    %s
  </os>`, uefiXML(name, secureBoot), boot)
		featuresXML = fmt.Sprintf(`<features>
    <acpi/>
    <apic/>%s%s
  </features>`, smmStr, kvmHiddenXML)
		return osXML, featuresXML
	}
	osXML = fmt.Sprintf(`<os>
    <type arch='x86_64' machine='%s'>hvm</type>
    %s
  </os>`, xmlEscape(machine), boot)
	featuresXML = fmt.Sprintf(`<features>
    <acpi/>
    <apic/>%s
  </features>`, kvmHiddenXML)
	return osXML, featuresXML
}

// domainXMLTemplate is the libvirt XML WebKVM generates for a new VM. Every
// interpolated value is either escaped or comes from a fixed template.
const domainXMLTemplate = `<domain type='kvm'>
  <name>%s</name>
  <uuid>%s</uuid>
  <title>%s</title>
  %s
  <vcpu placement='static'>%d</vcpu>%s%s
  %s
  %s
  %s
  <clock offset='utc'>
    <timer name='rtc' tickpolicy='catchup'/>
    <timer name='pit' tickpolicy='delay'/>
    <timer name='hpet' present='no'/>
  </clock>
  <on_poweroff>destroy</on_poweroff>
  <on_reboot>restart</on_reboot>
  <on_crash>destroy</on_crash>
  <devices>
    <emulator>/usr/bin/qemu-system-x86_64</emulator>
    <controller type='usb' model='qemu-xhci'/>
    %s
    <disk type='%s' device='disk'>
      <driver %s/>
      %s
      <target dev='%s' bus='%s'/>
    </disk>
    %s
    %s
    %s
    %s<channel type='unix'>
      <target type='virtio' name='org.qemu.guest_agent.0'/>
    </channel>
    %s
    %s
    %s
  </devices>
</domain>`

// isBlockDevice reports whether the volume at path is a disk of the host, such
// as an iSCSI LUN or an LVM volume, and not an image file.
func isBlockDevice(path string) bool { return strings.HasPrefix(path, "/dev/") }

// diskSourceXML returns the type of a disk whose content is at path and its
// source element. QEMU refuses a block device given as a file.
func diskSourceXML(path string) (diskType, source string) {
	if isBlockDevice(path) {
		return "block", fmt.Sprintf("<source dev='%s'/>", xmlEscape(path))
	}
	return "file", fmt.Sprintf("<source file='%s'/>", xmlEscape(path))
}

func buildDomainXML(name, uuid, title, memoryXML string, vcpus int, iothreadsXML, cputuneXML, osXML, featuresXML, cpuXML, controllerXML, diskDriverAttrs, diskPath, targetDev, diskBus, isoXML, virtioISOXML, interfaceXML, serialXML, graphicsXML, videoXML, devicesExtra string) string {
	diskType, diskSource := diskSourceXML(diskPath)
	return fmt.Sprintf(domainXMLTemplate, xmlEscape(name), uuid, title, memoryXML, vcpus, iothreadsXML, cputuneXML, osXML, featuresXML, cpuXML, controllerXML, diskType, diskDriverAttrs, diskSource, xmlEscape(targetDev), xmlEscape(diskBus), isoXML, virtioISOXML, interfaceXML, serialXML, graphicsXML, videoXML, devicesExtra)
}

func buildCPUXML(cpuMode, cpuModel string, sockets, cores, threads *int, flags []string) string {
	if cpuMode == "" {
		cpuMode = "host-passthrough"
	}
	cpuMode = libvirtCPUMode(cpuMode)
	var topologyXML string
	if sockets != nil && cores != nil && threads != nil && *sockets > 0 && *cores > 0 && *threads > 0 {
		topologyXML = fmt.Sprintf("<topology sockets='%d' cores='%d' threads='%d'/>", *sockets, *cores, *threads)
	}

	var featuresBuilder strings.Builder
	for _, f := range flags {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		policy := "require"
		name := f
		if strings.HasPrefix(f, "+") {
			policy = "require"
			name = strings.TrimPrefix(f, "+")
		} else if strings.HasPrefix(f, "-") {
			policy = "disable"
			name = strings.TrimPrefix(f, "-")
		}
		if name != "" {
			featuresBuilder.WriteString(fmt.Sprintf("\n    <feature policy='%s' name='%s'/>", xmlEscape(policy), xmlEscape(name)))
		}
	}
	featuresXML := featuresBuilder.String()

	if cpuMode == "custom" && cpuModel != "" {
		inner := fmt.Sprintf("<model>%s</model>%s%s", xmlEscape(cpuModel), topologyXML, featuresXML)
		return fmt.Sprintf("<cpu mode='custom' match='exact'>%s</cpu>", inner)
	}

	if topologyXML != "" || featuresXML != "" {
		return fmt.Sprintf("<cpu mode='%s' check='none'>%s%s</cpu>", xmlEscape(cpuMode), topologyXML, featuresXML)
	}
	return fmt.Sprintf("<cpu mode='%s' check='none'/>", xmlEscape(cpuMode))
}

func updateOSTag(title, tag, value string) string {
	re := regexp.MustCompile(`\[` + tag + `=[^\]]*\]`)
	result := re.FindString(title)
	if result != "" {
		// ReplaceAllStringFunc so a '$' in value (e.g. "$1") is
		// inserted literally instead of being treated as a capture
		// group reference. The whole title is xmlEscape'd upstream.
		return re.ReplaceAllStringFunc(title, func(string) string {
			return "[" + tag + "=" + value + "]"
		})
	}
	return title + " [" + tag + "=" + value + "]"
}

// linuxBridgeCheck reports whether a network name is a traditional Linux
// bridge on the host. Extracted so tests can exercise the bridge branch of
// interfaceXML without requiring a real bridge device.
var linuxBridgeCheck = isLinuxBridge

// mainBridgeCheck returns the host's primary Linux bridge (vmbr0/br0).
// Extracted so tests can exercise interfaceXML's empty-network default.
var mainBridgeCheck = mainBridge

// interfaceXML renders the guest <interface> element. WebKVM v2.4 uses ONE
// network model: real OS-level Linux bridges (vmbr0, vmbr1, …). KVM always
// attaches with <interface type='bridge'><source bridge='vmbrX'/> — there
// is no libvirt virtual-network (NAT) path anymore. When the requested
// network is empty or not a host bridge, the host's main bridge is used.
func interfaceXML(net, model string) string {
	return interfaceXMLWithVLAN(net, model, nil)
}

// interfaceXMLForBridge renders a bridge NIC whose existence was already
// validated on the host that will run the domain (a remote connector).
func interfaceXMLForBridge(net, model string, vlanTag *int) string {
	return interfaceXMLBlock(net, model, vlanTag)
}

func interfaceXMLWithVLAN(net, model string, vlanTag *int) string {
	if net == "" || !linuxBridgeCheck(net) {
		net = mainBridgeCheck()
	}
	return interfaceXMLBlock(net, model, vlanTag)
}

func interfaceXMLBlock(net, model string, vlanTag *int) string {
	return interfaceXMLBlockKind("bridge", net, model, "", vlanTag)
}

func interfaceXMLBlockKind(kind, net, model, mode string, vlanTag *int) string {
	var vlanBlock string
	if vlanTag != nil && *vlanTag > 0 && *vlanTag <= 4094 {
		vlanBlock = fmt.Sprintf("\n      <vlan><tag id='%d'/></vlan>", *vlanTag)
	}
	var src string
	switch kind {
	case "network":
		src = fmt.Sprintf("<source network='%s'/>", xmlEscape(net))
	case "direct":
		if mode == "" || mode == "bridge" {
			mode = "bridge"
		}
		src = fmt.Sprintf("<source dev='%s' mode='%s'/>", xmlEscape(net), xmlEscape(mode))
	default:
		src = fmt.Sprintf("<source bridge='%s'/>", xmlEscape(net))
	}
	return fmt.Sprintf(`<interface type='%s'>
      %s%s
      <model type='%s'/>
    </interface>`, xmlEscape(kind), src, vlanBlock, xmlEscape(model))
}

// resolveNetworkKind tells how a selected network name attaches natively:
// "bridge" (host Linux bridge), "network" (libvirt network), "direct"
// (physical/bond NIC through macvtap) or "" when it is none of them.
func (c *Connector) resolveNetworkKind(name string) string {
	if name == "" {
		if mainBridge() != "" {
			return "bridge"
		}
		return ""
	}
	if c.bridgeExists(name) {
		return "bridge"
	}
	if c.libvirtNetworkName(name) {
		return "network"
	}
	if isPhysicalOrBondInterface(name) {
		return "direct"
	}
	return ""
}

// interfaceXMLFor renders the guest NIC for any native network kind. When
// net is empty the host's main bridge is used; an unknown explicit name
// fails instead of silently falling back to another network.
func (c *Connector) interfaceXMLFor(net, model string, vlanTag *int) (string, error) {
	kind := c.resolveNetworkKind(net)
	if kind == "" {
		if net == "" {
			return "", errNoPhysicalBridge
		}
		return "", badInput("network %q is not a host Linux bridge, libvirt network or physical interface", net)
	}
	if net == "" {
		net = mainBridge()
	}
	mode := ""
	if kind == "direct" {
		mode = "bridge"
	}
	return interfaceXMLBlockKind(kind, net, model, mode, vlanTag), nil
}

func attrValue(xml, attr string) string {
	re := regexp.MustCompile(attr + `='([^']+)'`)
	m := re.FindStringSubmatch(xml)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

func detectOSIcon(name, xmlDesc string) string {
	nameLower := strings.ToLower(name)
	switch {
	case strings.Contains(nameLower, "ubuntu"):
		return "ubuntu"
	case strings.Contains(nameLower, "debian"):
		return "debian"
	case strings.Contains(nameLower, "fedora"):
		return "fedora"
	case strings.Contains(nameLower, "centos"), strings.Contains(nameLower, "rhel"):
		return "centos"
	case strings.Contains(nameLower, "arch"):
		return "arch"
	case strings.Contains(nameLower, "windows"):
		return "windows"
	case strings.Contains(nameLower, "win"):
		return "windows"
	case strings.Contains(nameLower, "freebsd"):
		return "freebsd"
	case strings.Contains(nameLower, "opensuse"), strings.Contains(nameLower, "suse"):
		return "suse"
	case strings.Contains(nameLower, "alpine"):
		return "alpine"
	default:
		return "linux"
	}
}

func detectOSType(name, xmlDesc string) string {
	title := html.UnescapeString(extractTagValue(xmlDesc, "title"))
	if title != "" {
		re := regexp.MustCompile(`OSType=([^\s\]]+)`)
		m := re.FindStringSubmatch(title)
		if len(m) > 1 {
			return m[1]
		}
	}
	return detectOSIcon(name, xmlDesc)
}

func detectOSVersion(xmlDesc string) string {
	title := html.UnescapeString(extractTagValue(xmlDesc, "title"))
	if title != "" {
		re := regexp.MustCompile(`OSVersion=([^\s\]]+)`)
		m := re.FindStringSubmatch(title)
		if len(m) > 1 {
			return m[1]
		}
	}
	return ""
}

func extractDiskSize(xmlDesc string) int64 {
	// Simple extraction from domain XML
	lines := strings.Split(xmlDesc, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "<capacity unit=") {
			capStr := extractTagValue(line, "capacity")
			unit := extractTagAttr(line, "unit")
			val, err := strconv.ParseInt(capStr, 10, 64)
			if err != nil {
				continue
			}
			switch strings.ToLower(unit) {
			case "bytes", "b":
				return val / (1024 * 1024 * 1024)
			case "kb", "k":
				return val / (1024 * 1024)
			case "mb", "m":
				return val / 1024
			case "gb", "g":
				return val
			}
			return val
		}
	}
	return 0
}

func extractTagValue(xml, tag string) string {
	re := regexp.MustCompile(`<` + tag + `[^>]*>(.*?)</` + tag + `>`)
	m := re.FindStringSubmatch(xml)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

func (c *Connector) parseDisks(xmlDesc string) []models.DiskInfo {
	return c.parseDisksFiltered(xmlDesc, false)
}

// parseDisksFiltered returns the list of <disk> elements. When
// disksOnly is true, CD-ROMs (device='cdrom') are excluded; the rest
// of the codebase passes false because the UI shows the VM's full
// disk list (including the optical drive), but exports and disk
// resize must skip CD-ROMs because they aren't real disks.

// deepestSourcePath extracts the root (deepest backing file) source path from a
// disk XML fragment when libvirt includes the <backingStore> chain.
func deepestSourcePath(diskXML string) string {
	re := regexp.MustCompile(`<source\b[^>]*file='([^']+)'`)
	matches := re.FindAllStringSubmatch(diskXML, -1)
	// A single source means there is no backing chain in the XML; rely on qemu-img.
	if len(matches) <= 1 {
		return ""
	}
	// The last <source file> in the fragment is the root of the backing chain.
	return matches[len(matches)-1][1]
}

type rootName struct {
	mod  time.Time
	size int64
	name string
}

// rootDiskName returns the file name of the image at the bottom of a chain. It
// stays the same (e.g. "ubuntu-1.qcow2") when snapshots put others on top. It is
// for the VMs that are off, whose definition does not tell, so it is asked again
// only when the image has changed.
func (c *Connector) rootDiskName(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return filepath.Base(path)
	}
	if known, ok := c.rootNames.Load(path); ok && known.(rootName).mod.Equal(info.ModTime()) && known.(rootName).size == info.Size() {
		return known.(rootName).name
	}
	root := path
	for range 100 {
		below, err := backingFileOf(root)
		if err == nil && below != "" {
			err = filesAnswer(below)
		}
		if err != nil {
			return filepath.Base(path)
		}
		if below == "" {
			break
		}
		root = below
	}
	c.rootNames.Store(path, rootName{info.ModTime(), info.Size(), filepath.Base(root)})
	return filepath.Base(root)
}

func (c *Connector) parseDisksFiltered(xmlDesc string, disksOnly bool) []models.DiskInfo {
	disks := make([]models.DiskInfo, 0)
	// Use [\s\S]*? to match multiline XML (Go regex default is DOTALL=false)
	re := regexp.MustCompile(`<disk\b([^>]*)>[\s\S]*?</disk>`)
	matches := re.FindAllString(xmlDesc, -1)
	for _, d := range matches {
		device := attrValue(d, "device")
		if disksOnly && device == "cdrom" {
			continue
		}
		dType := attrValue(d, "type")
		bus := ""
		var targetDev string
		targetRe := regexp.MustCompile(`<target\b[^>]*dev='([^']+)'[^>]*bus='([^']+)'`)
		tm := targetRe.FindStringSubmatch(d)
		if len(tm) > 2 && tm[2] != "" {
			targetDev = tm[1]
			bus = tm[2]
		} else if len(tm) > 1 {
			targetDev = tm[1]
			switch {
			case strings.HasPrefix(targetDev, "vd"):
				bus = "virtio"
			case strings.HasPrefix(targetDev, "hd"):
				bus = "ide"
			case strings.HasPrefix(targetDev, "sd"):
				bus = "sata"
			}
		}
		source := ""
		sourceRe := regexp.MustCompile(`<source\b[^>]*file='([^']+)'`)
		sm := sourceRe.FindStringSubmatch(d)
		if len(sm) > 1 {
			source = sm[1]
		}
		blockDev := ""
		blockDevRe := regexp.MustCompile(`<source\b[^>]*dev='([^']+)'`)
		bm := blockDevRe.FindStringSubmatch(d)
		if len(bm) > 1 {
			blockDev = bm[1]
		}
		var zvolName string
		if strings.HasPrefix(blockDev, "/dev/zvol/") {
			zvolName = strings.TrimPrefix(blockDev, "/dev/zvol/")
		}
		readOnly := strings.Contains(d, "<readonly/>") || strings.Contains(d, "<readonly>")
		pool, sizeGB := c.volPoolAndSize(source)
		displaySource := source
		if source != "" {
			if fm := diskDriverRe.FindStringSubmatch(d); len(fm) > 1 && fm[1] == "qcow2" {
				if ds := deepestSourcePath(d); ds != "" {
					displaySource = ds
				} else if !disksOnly && !c.isRemote() && !strings.Contains(d, "<backingStore") && c.filesAnswer(source) == nil {
					displaySource = c.rootDiskName(source)
				}
			}
		} else if zvolName != "" {
			displaySource = zvolName
		} else if blockDev != "" {
			displaySource = filepath.Base(blockDev)
		}
		wwn := ""
		if wm := regexp.MustCompile(`<wwn>([^<]+)</wwn>`).FindStringSubmatch(d); len(wm) > 1 {
			wwn = wm[1]
		}
		serial := ""
		if sm := regexp.MustCompile(`<serial>([^<]+)</serial>`).FindStringSubmatch(d); len(sm) > 1 {
			serial = sm[1]
		}
		alias := ""
		if am := regexp.MustCompile(`<alias\b[^>]*name='([^']+)'`).FindStringSubmatch(d); len(am) > 1 {
			alias = am[1]
		}
		disks = append(disks, models.DiskInfo{
			Device:   device,
			Bus:      bus,
			Target:   targetDev,
			Source:   source,
			BlockDev: blockDev,
			ZVol:     zvolName,
			Name:     filepath.Base(displaySource),
			Pool:     pool,
			SizeGB:   sizeGB,
			ReadOnly: readOnly,
			Type:     dType,
			WWN:      wwn,
			Serial:   serial,
			Alias:    alias,
		})
	}
	return disks
}

func parseNetworks(xmlDesc string) []models.NetIface {
	type xmlNetIface struct {
		Type string `xml:"type,attr"`
		MAC  struct {
			Address string `xml:"address,attr"`
		} `xml:"mac"`
		Source struct {
			Network string `xml:"network,attr"`
			Bridge  string `xml:"bridge,attr"`
			Dev     string `xml:"dev,attr"`
			Mode    string `xml:"mode,attr"`
		} `xml:"source"`
		Model struct {
			Type string `xml:"type,attr"`
		} `xml:"model"`
		VLAN struct {
			Tags []struct {
				ID int `xml:"id,attr"`
			} `xml:"tag"`
		} `xml:"vlan"`
		Link struct {
			State string `xml:"state,attr"`
		} `xml:"link"`
	}
	ifaces := make([]models.NetIface, 0)
	blockRe := regexp.MustCompile(`<interface\b[^>]*>([\s\S]*?)</interface>`)
	openRe := regexp.MustCompile(`<interface\b[^>]*>`)
	for _, block := range blockRe.FindAllString(xmlDesc, -1) {
		open := openRe.FindString(block)
		var x xmlNetIface
		if err := xml.Unmarshal([]byte(block), &x); err != nil {
			continue
		}
		iface := models.NetIface{
			Type:    x.Type,
			MAC:     x.MAC.Address,
			Model:   x.Model.Type,
			Mode:    x.Source.Mode,
			Network: x.Source.Network,
			Source:  x.Source.Bridge,
		}
		if iface.Type == "" {
			iface.Type = extractTagAttr(open, "type")
		}
		if iface.MAC == "" {
			iface.MAC = extractTagAttr(open, "address")
		}
		switch x.Type {
		case "direct":
			if iface.Source == "" {
				iface.Source = x.Source.Dev
			}
			if iface.Network == "" {
				iface.Network = x.Source.Dev
			}
		case "network":
			if iface.Source == "" {
				iface.Source = x.Source.Network
			}
		default: // bridge (and legacy entries without a type)
			if iface.Source == "" {
				iface.Source = x.Source.Network
			}
			if iface.Network == "" {
				iface.Network = iface.Source
			}
		}
		if iface.Network == "" {
			iface.Network = iface.Source
		}
		if iface.Source == "" {
			iface.Source = iface.Network
		}
		if iface.Type == "" {
			if iface.Source != "" {
				iface.Type = "bridge"
			}
		}
		if len(x.VLAN.Tags) > 0 && x.VLAN.Tags[0].ID > 0 {
			tag := x.VLAN.Tags[0].ID
			iface.VLANTag = &tag
		}
		if x.Link.State != "" {
			iface.LinkState = x.Link.State
		} else {
			iface.LinkState = "up"
		}
		ifaces = append(ifaces, iface)
	}
	return ifaces
}

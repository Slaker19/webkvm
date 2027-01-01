package libvirt

import (
	"regexp"
	"strings"
)

var (
	// soundRE takes both forms: libvirt adds the address as a child.
	soundRE = regexp.MustCompile(`(?s)<sound\b[^>]*(?:/>|>.*?</sound>)\s*`)

	machineAttrRE   = regexp.MustCompile(`machine=['"]([^'"]+)['"]`)
	pciControllerRE = regexp.MustCompile(`(?s)<controller\b[^>]*\btype=['"]pci['"][^>]*(?:/>|>.*?</controller>)\s*`)
	busAddressRE    = regexp.MustCompile(`<address type=['"]pci['"][^>]*/>\s*`)
	itcoWatchdogRE  = regexp.MustCompile(`(?s)<watchdog\b[^>]*model=['"]itco['"][^>]*(?:/>|>.*?</watchdog>)\s*`)
)

// setChipset changes the machine type. q35 has a PCIe bus and i440fx a PCI one,
// so the bus controllers and the place of every device in it go too, and
// libvirt gives them new ones. The address a passed-through card has on the
// host carries no type, so it stays.
func setChipset(xmlDesc, chipset string) string {
	if chipset == "i440fx" {
		chipset = "pc"
	}
	old := ""
	if m := machineAttrRE.FindStringSubmatch(xmlDesc); m != nil {
		old = m[1]
	}
	isQ35 := strings.Contains(chipset, "q35")
	if strings.Contains(old, "q35") == isQ35 {
		if chipset == "pc" || chipset == "q35" {
			return xmlDesc // same family: keep the exact version it has
		}
	} else {
		xmlDesc = pciControllerRE.ReplaceAllString(xmlDesc, "")
		xmlDesc = busAddressRE.ReplaceAllString(xmlDesc, "")
		xmlDesc = itcoWatchdogRE.ReplaceAllString(xmlDesc, "")
	}
	return machineAttrRE.ReplaceAllString(xmlDesc, "machine='"+xmlEscape(chipset)+"'")
}

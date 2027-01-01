package appliances

import "path"

// Installer pins the ISO of an entry whose Format is "iso". The
// VM gets the ISO as a CD and a separate blank disk to install on. Writing
// the ISO to the VM's only disk would boot it, but leave nowhere to install.
type Installer struct {
	URL    string
	SHA256 string
	Bytes  int64
	// MinVCPUs, MinRAMMB and MinDiskGB are what the installer refuses to go
	// below. Zero means the vendor only recommends a size.
	MinVCPUs  int
	MinRAMMB  int64
	MinDiskGB int64
	// File overrides the name used in the ISO pool.
	File string
}

// FileName is the name of the ISO in the pool.
func (i Installer) FileName() string {
	if i.File != "" {
		return i.File
	}
	return path.Base(i.URL)
}

const (
	pfSenseURL = "https://kr2.mirrors.naho.moe/naho/pfSense/2.7.2/pfSense-CE-2.7.2-RELEASE-amd64.iso"
	omvURL     = "https://sourceforge.net/projects/openmediavault/files/iso/8.3.1/openmediavault_8.3.1-amd64.iso/download"
	truenasURL = "https://download.truenas.com/TrueNAS-Fangtooth/25.04.0/TrueNAS-SCALE-25.04.0.iso"
	vyosURL    = "https://github.com/vyos/vyos-nightly-build/releases/download/2026.11.22-0018-rolling/vyos-2026.11.22-0018-rolling-generic-amd64.iso"
)

// Installers holds the installer media by catalog ID, with pinned checksums.
var Installers = map[string]Installer{
	// Archived CE media. Cross-check the uncompressed ISO against
	// https://www.ventoy.net/en/distro_iso/pfsense.html before changing the pin.
	"pfsense-ce": {
		URL: pfSenseURL, Bytes: 874672128,
		SHA256: "441005f79ea0c155bc4b830a2b4207f8c0804cf7b075d2a6489c0a136cbc5d51",
	},
	"zimaos": {
		URL: ZimaURL, Bytes: ZimaBytes,
		SHA256:   "f90a1982328bce0579adc448ae075772526f6bf416b534df3a6ee3452fb3eabf",
		MinVCPUs: 2, MinRAMMB: 4096, MinDiskGB: 32,
	},
	"openmediavault": {
		URL: omvURL, Bytes: 1244774400, File: "openmediavault_8.3.1-amd64.iso",
		SHA256:    "5ada7dea09dbb10365b6f245515e71c79c5398d8f8f1acda675ee6d8b572d2e5",
		MinDiskGB: 8,
	},
	"truenas-scale": {
		URL: truenasURL, Bytes: 1967955968,
		SHA256:    "6591a8b56dcb4a5868096c4118e5b570616cca67a4bbddf8eec1f0d8cbc1c698",
		MinDiskGB: 16,
	},
	"vyos": {
		URL: vyosURL, Bytes: 646971392,
		SHA256:    "9c7915e8c113ed371e23115610d9d1d6e642e466844eed10cd74ed2c207e8123",
		MinDiskGB: 2,
	},
}

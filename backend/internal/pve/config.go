// Package pve migrates guests from a Proxmox VE node into WebKVM.
//
// The Proxmox API is used for listing guests, reading their configuration and
// driving vzdump, because it is the documented, authenticated way to ask the
// node to produce a backup. The file work (vma extract, qemu-img convert and
// the transfer itself) runs over SSH: the Proxmox API has no endpoint that
// hands back a backup archive, so there is no other way to move the bytes.
//
// The package is deliberately CGO-free so webkvm-cli can use it. It therefore
// writes its own archive instead of importing internal/backupstore, which
// pulls in libvirt.
package pve

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// GuestType distinguishes the two kinds of Proxmox guest.
type GuestType string

const (
	TypeQEMU GuestType = "qemu"
	TypeLXC  GuestType = "lxc"
)

// Guest is one row of the Proxmox guest inventory.
type Guest struct {
	VMID          int       `json:"vmid"`
	Name          string    `json:"name"`
	Type          GuestType `json:"type"`
	Node          string    `json:"node"`
	Status        string    `json:"status"`
	VCPUs         int       `json:"vcpus"`
	MemoryMB      int       `json:"memory_mb"`
	DisksGB       int64     `json:"disks_gb"`
	Snapshots     int       `json:"snapshots"`
	SnapshotNames []string  `json:"snapshot_names,omitempty"`
}

// Disk is one disk entry of a QEMU guest, keyed by its Proxmox device name.
type Disk struct {
	Key      string // sata0, scsi1, virtio0, ide2
	Bus      string // sata, scsi, virtio, ide
	Index    int
	Volume   string // nvme0:104/vm-104-disk-1.raw
	SizeGB   int64
	CDROM    bool
	ReadOnly bool
	Discard  bool
}

// NIC is one network interface of a QEMU guest.
type NIC struct {
	Index int
	Model string
	MAC   string
	VLAN  int
}

// Config is the part of a QEMU guest configuration this package understands.
// Everything not represented here is reported as a warning by Warnings, never
// silently dropped.
type Config struct {
	VMID        int
	Name        string
	MemoryMB    int
	Cores       int
	Sockets     int
	BIOS        string
	Machine     string
	SCSIHW      string
	CPUModel    string
	OSType      string
	VGA         string
	OnBoot      bool
	Localtime   bool
	Agent       bool
	Description string
	Tags        []string
	BootOrder   []string
	Disks       []Disk
	NICs        []NIC
	EFIDisk     *Disk
	EFIType     string
	TPMVersion  string
}

var (
	diskKeyRE = regexp.MustCompile(`^(sata|scsi|virtio|ide)(\d+)$`)
	nicKeyRE  = regexp.MustCompile(`^net(\d+)$`)
	sizeRE    = regexp.MustCompile(`^(\d+)([KMGT]?)$`)
)

// ParseConfig builds a Config from the flat key/value form both `qm config`
// and GET /nodes/{node}/qemu/{vmid}/config return.
func ParseConfig(vmid int, raw map[string]string) (Config, error) {
	c := Config{
		VMID:        vmid,
		BIOS:        "seabios",
		Machine:     "pc",
		SCSIHW:      "lsi",
		Cores:       1,
		Sockets:     1,
		MemoryMB:    512,
		Description: raw["description"],
	}
	c.Name = strings.TrimSpace(raw["name"])
	if c.Name == "" {
		c.Name = fmt.Sprintf("vm%d", vmid)
	}
	if v, err := strconv.Atoi(raw["memory"]); err == nil && v > 0 {
		c.MemoryMB = v
	}
	if v, err := strconv.Atoi(raw["cores"]); err == nil && v > 0 {
		c.Cores = v
	}
	if v, err := strconv.Atoi(raw["sockets"]); err == nil && v > 0 {
		c.Sockets = v
	}
	if v := strings.TrimSpace(raw["bios"]); v != "" {
		c.BIOS = v
	}
	if v := strings.TrimSpace(raw["machine"]); v != "" {
		c.Machine = v
	}
	if v := strings.TrimSpace(raw["scsihw"]); v != "" {
		c.SCSIHW = v
	}
	c.CPUModel = strings.TrimSpace(raw["cpu"])
	c.OSType = strings.TrimSpace(raw["ostype"])
	c.VGA = strings.TrimSpace(raw["vga"])
	c.OnBoot = truthy(raw["onboot"])
	c.Localtime = truthy(raw["localtime"])
	c.Agent = agentEnabled(raw["agent"])
	if v := strings.TrimSpace(raw["tags"]); v != "" {
		for _, tag := range strings.Split(v, ";") {
			if tag = strings.TrimSpace(tag); tag != "" {
				c.Tags = append(c.Tags, tag)
			}
		}
	}
	c.BootOrder = parseBootOrder(raw["boot"])

	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch {
		case k == "efidisk0":
			d, efitype, err := parseDisk(k, raw[k])
			if err != nil {
				return c, err
			}
			c.EFIDisk = &d
			c.EFIType = efitype
		case k == "tpmstate0":
			c.TPMVersion = firstNonEmpty(attrValue(raw[k], "version"), "2.0")
		case diskKeyRE.MatchString(k):
			d, _, err := parseDisk(k, raw[k])
			if err != nil {
				return c, err
			}
			c.Disks = append(c.Disks, d)
		case nicKeyRE.MatchString(k):
			n := parseNIC(k, raw[k])
			if n.MAC == "" && n.Model == "" {
				continue
			}
			c.NICs = append(c.NICs, n)
		}
	}
	return c, nil
}

func parseDisk(key, value string) (Disk, string, error) {
	m := diskKeyRE.FindStringSubmatch(key)
	if m == nil {
		// efidisk0 / tpmstate0 carry no bus; keep the volume only.
		d := Disk{Key: key, Bus: "none", Volume: firstField(value)}
		d.SizeGB = parseSizeGB(attrValue(value, "size"))
		return d, attrValue(value, "efitype"), nil
	}
	idx, err := strconv.Atoi(m[2])
	if err != nil {
		return Disk{}, "", fmt.Errorf("disk key %q: %w", key, err)
	}
	d := Disk{
		Key:      key,
		Bus:      m[1],
		Index:    idx,
		Volume:   firstField(value),
		SizeGB:   parseSizeGB(attrValue(value, "size")),
		CDROM:    attrValue(value, "media") == "cdrom",
		ReadOnly: truthy(attrValue(value, "ro")),
		Discard:  truthy(attrValue(value, "discard")),
	}
	return d, "", nil
}

func parseNIC(key, value string) NIC {
	n := NIC{Index: 0}
	if m := nicKeyRE.FindStringSubmatch(key); m != nil {
		n.Index, _ = strconv.Atoi(m[1])
	}
	for _, part := range strings.Split(value, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch {
		case isNICModel(k):
			n.Model = k
			if isMAC(v) {
				n.MAC = strings.ToUpper(v)
			}
		case k == "model":
			n.Model = v
		case k == "bridge":
			// The Proxmox bridge does not exist on the destination host;
			// the caller picks the WebKVM network instead.
		case k == "tag":
			if t, err := strconv.Atoi(v); err == nil {
				n.VLAN = t
			}
		}
	}
	return n
}

func isNICModel(s string) bool {
	switch s {
	case "virtio", "e1000", "e1000e", "rtl8139", "vmxnet3", "i82551", "i82557b", "i82559er", "ne2k_pci", "pcnet":
		return true
	}
	return false
}

// isMAC reports whether s is a colon-separated MAC address.
func isMAC(s string) bool {
	parts := strings.Split(s, ":")
	if len(parts) != 6 {
		return false
	}
	for _, p := range parts {
		if len(p) != 2 {
			return false
		}
		for _, r := range p {
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return false
			}
		}
	}
	return true
}

func parseBootOrder(raw string) []string {
	raw = strings.TrimSpace(raw)
	for _, prefix := range []string{"order=", "legacy="} {
		if v, ok := strings.CutPrefix(raw, prefix); ok {
			raw = v
			break
		}
	}
	var out []string
	for _, dev := range strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == ',' }) {
		if dev = strings.TrimSpace(dev); dev != "" {
			out = append(out, dev)
		}
	}
	return out
}

// parseSizeGB converts a Proxmox size ("80G", "528K", "4M") to whole GB,
// rounding up so a 528K EFI disk is reported as 1 rather than 0.
func parseSizeGB(s string) int64 {
	m := sizeRE.FindStringSubmatch(strings.ToUpper(strings.TrimSpace(s)))
	if m == nil {
		return 0
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0
	}
	switch m[2] {
	case "K":
		return (n + (1 << 20) - 1) >> 20
	case "M":
		return (n + 1023) / 1024
	case "G":
		return n
	case "T":
		return n * 1024
	default:
		return (n + (1 << 30) - 1) >> 30
	}
}

// attrValue returns the value of key inside a Proxmox comma-separated
// property list, or "".
func attrValue(list, key string) string {
	for _, part := range strings.Split(list, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstField(list string) string {
	first, _, _ := strings.Cut(list, ",")
	return strings.TrimSpace(first)
}

func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func agentEnabled(s string) bool {
	s = strings.TrimSpace(s)
	if truthy(s) {
		return true
	}
	return truthy(attrValue(s, "enabled"))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

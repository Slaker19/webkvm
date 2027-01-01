package libvirt

import (
	"encoding/xml"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"libvirt.org/go/libvirt"
)

// To revert to a snapshot made with the VM on, libvirt puts a new layer over each
// disk, and also over the image of each CD drive, although nothing writes to it.
// Deleting the snapshot would then merge that layer into the image, which fails
// while another VM has the same one in its drive.

// driveLayer is a read-only drive of a snapshot: its image and the layers that
// libvirt put over it.
type driveLayer struct {
	image, format string
	layers        []string
}

type driveLayers map[string]driveLayer

var (
	snapshotDiskRe = regexp.MustCompile(`<disk name='([^']*)' snapshot='external'[^>]*>[\s\S]*?</disk>`)
	anyDiskRe      = regexp.MustCompile(`<disk\b[\s\S]*?</disk>`)
	driverTypeRe   = regexp.MustCompile(`(<driver\b[^>]*\btype=)'[^']*'`)
	// libvirt names a layer after its image, with the time instead of the extension.
	revertLayerRe = regexp.MustCompile(`\.\d{10,}$`)
)

func parseDriveLayers(desc string) (driveLayers, error) {
	type layers []struct {
		Name   string `xml:"name,attr"`
		Kind   string `xml:"snapshot,attr"`
		Source struct {
			File string `xml:"file,attr"`
		} `xml:"source"`
	}
	type disks []struct {
		ReadOnly *struct{} `xml:"readonly"`
		Driver   struct {
			Type string `xml:"type,attr"`
		} `xml:"driver"`
		Source struct {
			File string `xml:"file,attr"`
		} `xml:"source"`
		Target struct {
			Dev string `xml:"dev,attr"`
		} `xml:"target"`
	}
	var x struct {
		Layers  layers `xml:"disks>disk"`
		Revert  layers `xml:"revertDisks>disk"`
		Running disks  `xml:"domain>devices>disk"`
		Config  disks  `xml:"inactiveDomain>devices>disk"`
	}
	if err := xml.Unmarshal([]byte(desc), &x); err != nil {
		return nil, fmt.Errorf("parse snapshot: %w", err)
	}
	all := driveLayers{}
	for _, d := range append(x.Running, x.Config...) {
		if d.ReadOnly != nil && d.Source.File != "" {
			drive := all[d.Target.Dev]
			drive.image, drive.format = d.Source.File, d.Driver.Type
			all[d.Target.Dev] = drive
		}
	}
	for _, l := range append(x.Layers, x.Revert...) {
		if drive, ok := all[l.Name]; ok && l.Kind == "external" && l.Source.File != drive.image {
			drive.layers = append(drive.layers, l.Source.File)
			all[l.Name] = drive
		}
	}
	maps.DeleteFunc(all, func(_ string, drive driveLayer) bool { return len(drive.layers) == 0 })
	return all, nil
}

// removedFrom returns the XML of the snapshot without those layers.
func (d driveLayers) removedFrom(desc string) string {
	return snapshotDiskRe.ReplaceAllStringFunc(desc, func(disk string) string {
		dev := snapshotDiskRe.FindStringSubmatch(disk)[1]
		if _, ok := d[dev]; !ok {
			return disk
		}
		return "<disk name='" + dev + "' snapshot='no'/>"
	})
}

// putBack returns the XML of the domain with the images in their drives again. A
// drive with something else in it stays as it is.
func (d driveLayers) putBack(xmlDesc string) string {
	return anyDiskRe.ReplaceAllStringFunc(xmlDesc, func(disk string) string {
		dev, file := diskTargetRe.FindStringSubmatch(disk), diskSourceRe.FindStringSubmatch(disk)
		if dev == nil || file == nil {
			return disk
		}
		drive, ok := d[dev[1]]
		if !ok || !slices.ContainsFunc(drive.layers, func(l string) bool { return xmlEscape(l) == file[1] }) {
			return disk
		}
		disk = strings.Replace(disk, file[0], "<source file='"+xmlEscape(drive.image)+"'/>", 1)
		return driverTypeRe.ReplaceAllString(disk, "${1}'"+xmlEscape(drive.format)+"'")
	})
}

// unlayerDrives undoes in the CD drives what a revert to snap did.
func (c *Connector) unlayerDrives(dom *libvirt.Domain, snap *libvirt.DomainSnapshot) {
	if err := c.tryUnlayerDrives(dom, snap); err != nil {
		slog.Warn("snapshot_drives", "err", err)
	}
}

func (c *Connector) tryUnlayerDrives(dom *libvirt.Domain, snap *libvirt.DomainSnapshot) error {
	desc, err := snap.GetXMLDesc(libvirt.DOMAIN_SNAPSHOT_XML_SECURE)
	if err != nil {
		return err
	}
	drives, err := parseDriveLayers(desc)
	if err != nil || len(drives) == 0 {
		return err
	}
	xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE | libvirt.DOMAIN_XML_SECURE)
	if err != nil {
		return err
	}
	if fixed := drives.putBack(xmlDesc); fixed != xmlDesc {
		defined, err := c.defineDomain(fixed, TrustedDomain)
		if err != nil {
			return fmt.Errorf("put the images back in the drives: %w", err)
		}
		defined.Free()
	}
	if strings.Contains(desc, "<revertDisks") {
		// With snapshots above it, the layers are only there, and defining the
		// snapshot again would lose them: see keepSnapshotImages.
		return nil
	}
	flags := libvirt.DOMAIN_SNAPSHOT_CREATE_REDEFINE
	if current, err := snap.IsCurrent(0); err == nil && current {
		flags |= libvirt.DOMAIN_SNAPSHOT_CREATE_CURRENT
	}
	redefined, err := dom.CreateSnapshotXML(drives.removedFrom(desc), flags)
	if err != nil {
		return fmt.Errorf("take the drives out of the snapshot: %w", err)
	}
	redefined.Free()
	if active, err := dom.IsActive(); err != nil || active || c.isRemote() {
		return err
	}
	// A snapshot made after the revert, with an older version, can need them.
	snaps, err := dom.ListAllSnapshots(0)
	if err != nil {
		return err
	}
	var all strings.Builder
	for i := range snaps {
		if other, err := snaps[i].GetXMLDesc(0); err == nil {
			all.WriteString(other)
		} else {
			all.WriteString(desc)
		}
		snaps[i].Free()
	}
	for _, drive := range drives {
		for _, layer := range drive.layers {
			if filepath.Dir(layer) == filepath.Dir(drive.image) && revertLayerRe.MatchString(layer) && !strings.Contains(all.String(), "'"+xmlEscape(layer)+"'") {
				_ = os.Remove(layer)
			}
		}
	}
	return nil
}

package libvirt

import (
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"

	"libvirt.org/go/libvirt"
)

// diskSnapshotState is the state of a snapshot made with the VM on without its
// memory.
var diskSnapshotState = regexp.MustCompile(`(<state>)disk-snapshot(</state>)`)

// firstExternalRevert is the libvirt version that can revert to a snapshot whose
// data is in another image.
const firstExternalRevert = 9_009_000

// asStoppedSnapshot defines a disk-only snapshot again as one made with the VM
// off, which is how its disks look: libvirt refuses to revert to the "disk-snapshot"
// state. It does not let that state change in place, so the definition is
// replaced; the images are not touched, because forget only drops the definition.
// It returns nil if this libvirt could not use it.
func asStoppedSnapshot(dom *libvirt.Domain, snap *libvirt.DomainSnapshot, forget libvirt.DomainSnapshotDeleteFlags) (*libvirt.DomainSnapshot, error) {
	conn, err := dom.DomainGetConnect()
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = conn.Close() }()
	if v, err := conn.GetLibVersion(); err != nil || v < firstExternalRevert {
		return nil, err
	}
	desc, err := snap.GetXMLDesc(libvirt.DOMAIN_SNAPSHOT_XML_SECURE)
	if err != nil {
		return nil, fmt.Errorf("snapshot xml: %w", err)
	}
	flags := libvirt.DOMAIN_SNAPSHOT_CREATE_REDEFINE
	if current, err := snap.IsCurrent(0); err == nil && current {
		flags |= libvirt.DOMAIN_SNAPSHOT_CREATE_CURRENT
	}
	// Without their parent, libvirt hangs the children from the one above it.
	list, err := snap.ListAllChildren(0)
	if err != nil {
		return nil, fmt.Errorf("list children: %w", err)
	}
	children := make([]string, 0, len(list))
	for i := range list {
		child, xerr := list[i].GetXMLDesc(libvirt.DOMAIN_SNAPSHOT_XML_SECURE)
		list[i].Free()
		err = errors.Join(err, xerr)
		children = append(children, child)
	}
	if err != nil {
		return nil, fmt.Errorf("snapshot xml: %w", err)
	}

	if err := snap.Delete(forget); err != nil {
		return nil, fmt.Errorf("replace snapshot definition: %w", err)
	}
	stopped, err := dom.CreateSnapshotXML(diskSnapshotState.ReplaceAllString(desc, "${1}shutoff${2}"), flags)
	if err != nil {
		err = fmt.Errorf("replace snapshot definition: %w", err)
		if same, err2 := dom.CreateSnapshotXML(desc, flags); err2 == nil {
			same.Free()
		} else {
			slog.Error("snapshot_definition_lost", "err", err2, "xml_bytes", len(desc))
			return nil, errors.Join(err, err2)
		}
	}
	for _, child := range children {
		again, cerr := dom.CreateSnapshotXML(child, libvirt.DOMAIN_SNAPSHOT_CREATE_REDEFINE)
		if cerr != nil {
			// It stays usable, one level up.
			slog.Warn("snapshot_child_not_reattached", "err", cerr)
			continue
		}
		again.Free()
	}
	if err != nil {
		return nil, err
	}
	return stopped, nil
}

// snapshotImages says which images a snapshot is about.
type snapshotImages struct {
	// base are the disks as they were: the snapshot itself. Nothing may touch them.
	base []string
	// overlays are the images that came after. When the VM goes from this snapshot
	// to another, libvirt deletes them.
	overlays []string
}

func parseSnapshotImages(desc string) (snapshotImages, error) {
	type layers []struct {
		Kind   string `xml:"snapshot,attr"`
		Source struct {
			File string `xml:"file,attr"`
		} `xml:"source"`
	}
	type disks []struct {
		Source struct {
			File string `xml:"file,attr"`
		} `xml:"source"`
	}
	var x struct {
		Disks   layers `xml:"disks>disk"`
		Revert  layers `xml:"revertDisks>disk"`
		Running disks  `xml:"domain>devices>disk"`
		Config  disks  `xml:"inactiveDomain>devices>disk"`
	}
	var s snapshotImages
	if err := xml.Unmarshal([]byte(desc), &x); err != nil {
		return s, fmt.Errorf("parse snapshot: %w", err)
	}
	for _, d := range append(x.Running, x.Config...) {
		if d.Source.File != "" && !slices.Contains(s.base, d.Source.File) {
			s.base = append(s.base, d.Source.File)
		}
	}
	after := x.Revert
	if len(after) == 0 {
		after = x.Disks
	}
	for _, d := range after {
		if d.Kind == "external" && d.Source.File != "" {
			s.overlays = append(s.overlays, d.Source.File)
		}
	}
	return s, nil
}

// keepSnapshotImages stops a revert from deleting images that other snapshots
// need. With snapshots above the current one, libvirt knows what to delete only
// from its revertDisks, and those are lost whenever the snapshot is defined again
// (versions before 0.1.27 did so after each revert). It would then delete the
// image under those snapshots.
//
// The returned function has to be called after the revert, with its result.
func (c *Connector) keepSnapshotImages(dom *libvirt.Domain) (func(reverted bool) error, error) {
	nothing := func(bool) error { return nil }
	current, err := dom.SnapshotCurrent(0)
	if err != nil {
		return nothing, nil // none
	}
	defer current.Free()
	desc, err := current.GetXMLDesc(0)
	if err != nil {
		return nil, fmt.Errorf("snapshot xml: %w", err)
	}
	from, err := parseSnapshotImages(desc)
	if err != nil {
		return nil, err
	}
	list, err := dom.ListAllSnapshots(0)
	if err != nil {
		return nil, fmt.Errorf("list snapshots: %w", err)
	}
	var needed []string
	for i := range list {
		desc, xerr := list[i].GetXMLDesc(0)
		list[i].Free()
		s, perr := parseSnapshotImages(desc)
		err = errors.Join(err, xerr, perr)
		needed = append(needed, s.base...)
	}
	if err != nil {
		return nil, fmt.Errorf("read snapshots: %w", err)
	}
	danger := slices.DeleteFunc(from.overlays, func(image string) bool { return !slices.Contains(needed, image) })
	if len(danger) == 0 {
		return nothing, nil
	}
	if c.isRemote() {
		return nil, fmt.Errorf("going back to this snapshot would delete %s, which other snapshots need", danger[0])
	}
	// The disks in use now belong to no snapshot, and libvirt will not know it.
	xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		return nil, err
	}
	var unused []string
	for _, d := range domainDisks(xmlDesc) {
		if revertLayerRe.MatchString(d.path) && !slices.Contains(needed, d.path) {
			unused = append(unused, d.path)
		}
	}
	putBack, err := holdFiles(danger)
	if err != nil {
		return nil, fmt.Errorf("going back to this snapshot would delete images that others need: %w", err)
	}
	return func(reverted bool) error {
		if err := putBack(); err != nil {
			return fmt.Errorf("keep the images of other snapshots: %w", err)
		}
		if !reverted {
			return nil
		}
		xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
		if err != nil {
			return nil //nolint:nilerr // the revert went well; only a file is left over
		}
		for _, d := range domainDisks(xmlDesc) {
			unused = slices.DeleteFunc(unused, func(image string) bool { return image == d.path })
		}
		for _, image := range unused {
			if err := os.Remove(image); err != nil && !errors.Is(err, os.ErrNotExist) {
				slog.Warn("snapshot_old_layer", "err", err)
			}
		}
		return nil
	}, nil
}

// holdFiles gives each file a second name, and returns the function that takes it
// away, after putting back the files deleted in between.
func holdFiles(paths []string) (func() error, error) {
	const suffix = ".webkvm-keep"
	var held []string
	putBack := func() (err error) {
		for _, path := range held {
			if _, serr := os.Lstat(path); errors.Is(serr, os.ErrNotExist) {
				err = errors.Join(err, os.Rename(path+suffix, path))
			} else {
				err = errors.Join(err, os.Remove(path+suffix))
			}
		}
		return err
	}
	for _, path := range paths {
		if err := os.Link(path, path+suffix); err != nil {
			return nil, errors.Join(err, putBack())
		}
		held = append(held, path)
	}
	return putBack, nil
}

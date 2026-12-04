package libvirt

import (
	"encoding/xml"
	"fmt"
	"path/filepath"

	"libvirt.org/go/libvirt"

	"webkvm/internal/models"
)

type diskSource struct {
	File   string `xml:"file,attr"`
	Device string `xml:"dev,attr"`
	Pool   string `xml:"pool,attr"`
	Volume string `xml:"volume,attr"`
}

type diskBackingStore struct {
	Source  diskSource        `xml:"source"`
	Backing *diskBackingStore `xml:"backingStore"`
}

type domainDiskSources struct {
	paths   map[string]bool
	volumes map[[2]string]bool
	remote  bool
}

func newDomainDiskSources(remote bool) domainDiskSources {
	return domainDiskSources{paths: make(map[string]bool), volumes: make(map[[2]string]bool), remote: remote}
}

func (s domainDiskSources) pathKey(path string) string {
	if !s.remote {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
	}
	return filepath.Clean(path)
}

func (s domainDiskSources) addXML(desc string) error {
	var domain struct {
		Disks []diskBackingStore `xml:"devices>disk"`
	}
	if err := xml.Unmarshal([]byte(desc), &domain); err != nil {
		return err
	}
	for i := range domain.Disks {
		for disk := &domain.Disks[i]; disk != nil; disk = disk.Backing {
			src := disk.Source
			if src.File != "" {
				s.paths[s.pathKey(src.File)] = true
			}
			if src.Device != "" {
				s.paths[s.pathKey(src.Device)] = true
			}
			if src.Pool != "" && src.Volume != "" {
				s.volumes[[2]string{src.Pool, src.Volume}] = true
			}
		}
	}
	return nil
}

func (s domainDiskSources) contains(vol models.StorageVolume) bool {
	return s.volumes[[2]string{vol.Pool, vol.Name}] ||
		(vol.Path != "" && s.paths[s.pathKey(vol.Path)])
}

func (c *Connector) diskSourcesInUse() (domainDiskSources, error) {
	sources := newDomainDiskSources(c.isRemote())
	domains, err := c.conn.ListAllDomains(0)
	if err != nil {
		return sources, err
	}
	defer func() {
		for i := range domains {
			domains[i].Free()
		}
	}()
	for i := range domains {
		dom := &domains[i]
		if err := collectDomainDiskSources(dom, sources); err != nil {
			return sources, fmt.Errorf("inspect domain disks: %w", err)
		}
	}
	return sources, nil
}

func collectDomainDiskSources(dom *libvirt.Domain, sources domainDiskSources) error {
	desc, err := dom.GetXMLDesc(0)
	if err != nil {
		return err
	}
	if err := sources.addXML(desc); err != nil {
		return err
	}
	active, err := dom.IsActive()
	if err != nil || !active {
		return err
	}
	persistent, err := dom.IsPersistent()
	if err != nil || !persistent {
		return err
	}
	// A disk can be configured for the next boot without being attached live.
	desc, err = dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		return err
	}
	return sources.addXML(desc)
}

package libvirt

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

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

// Prevent a clone or snapshot operation from publishing a seed reference
// between the cleanup inventory and unlink.
var seedReferencesMu sync.RWMutex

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
		return storagePathIdentity(path)
	}
	return filepath.Clean(path)
}

func (s domainDiskSources) addXML(desc string) error {
	var domain diskSourceDomain
	if err := xml.Unmarshal([]byte(desc), &domain); err != nil {
		return err
	}
	s.addDisks(domain.Disks)
	return nil
}

type diskSourceDomain struct {
	Disks []diskBackingStore `xml:"devices>disk"`
}

func (s domainDiskSources) addSnapshotXML(desc string) error {
	var snap struct {
		Domain         diskSourceDomain `xml:"domain"`
		InactiveDomain diskSourceDomain `xml:"inactiveDomain"`
	}
	if err := xml.Unmarshal([]byte(desc), &snap); err != nil {
		return err
	}
	s.addDisks(snap.Domain.Disks)
	s.addDisks(snap.InactiveDomain.Disks)
	return nil
}

func (s domainDiskSources) addDisks(disks []diskBackingStore) {
	for i := range disks {
		for disk := &disks[i]; disk != nil; disk = disk.Backing {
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
}

func (s domainDiskSources) contains(vol models.StorageVolume) bool {
	return s.volumes[[2]string{vol.Pool, vol.Name}] ||
		(vol.Path != "" && s.paths[s.pathKey(vol.Path)])
}

func (c *Connector) diskSourcesInUse() (domainDiskSources, error) {
	return c.collectDiskSources(false)
}

func (c *Connector) collectDiskSources(includeSnapshots bool) (domainDiskSources, error) {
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
		if includeSnapshots {
			if err := collectSnapshotDiskSources(dom, sources); err != nil {
				return sources, fmt.Errorf("inspect snapshot disks: %w", err)
			}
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

// StoragePathInUse checks current and next-boot VM definitions without a
// volume lookup. A missing file can still be a configured disk source.
func (c *Connector) StoragePathInUse(poolName, volName, path string) (bool, error) {
	if err := c.ensureConnected(); err != nil {
		return false, err
	}
	sources, err := c.diskSourcesInUse()
	if err != nil {
		return false, err
	}
	return sources.contains(models.StorageVolume{Pool: poolName, Name: volName, Path: path}), nil
}

// Resolve directory aliases even when the final file is missing. Follow
// final symlinks separately so a disk source can be a dangling symlink.
func storagePathIdentity(path string) string {
	path = filepath.Clean(path)
	if filesAnswer(path) != nil {
		return path // nothing that can be used now is the same file
	}
	for range 40 {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			return real
		}
		if parent, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
			path = filepath.Join(parent, filepath.Base(path))
		}
		target, err := os.Readlink(path)
		if err != nil {
			break
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = filepath.Clean(target)
	}
	return path
}

// RemoveUnusedSeedISO removes a caller-identified local seed only after
// libvirt confirms no live, persistent or snapshot XML still references it.
func (c *Connector) RemoveUnusedSeedISO(path string) (bool, error) {
	if c.isRemote() {
		return false, fmt.Errorf("seed cleanup requires the local libvirt connection")
	}
	if err := c.ensureConnected(); err != nil {
		return false, err
	}
	seedReferencesMu.Lock()
	defer seedReferencesMu.Unlock()

	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("seed path is not a regular file")
	}
	sources, err := c.collectDiskSources(true)
	if err != nil {
		return false, err
	}
	if sources.paths[sources.pathKey(path)] {
		return false, nil
	}
	if err := os.Remove(path); err != nil {
		return false, err
	}
	// Reverts to snapshots put layers over it, of no use without it.
	layers, _ := filepath.Glob(strings.TrimSuffix(path, filepath.Ext(path)) + ".[0-9]*")
	for _, layer := range layers {
		if revertLayerRe.MatchString(layer) && !sources.paths[sources.pathKey(layer)] {
			_ = os.Remove(layer)
		}
	}
	return true, nil
}

func collectSnapshotDiskSources(dom *libvirt.Domain, sources domainDiskSources) error {
	snapshots, err := dom.ListAllSnapshots(0)
	if err != nil {
		return err
	}
	defer func() {
		for i := range snapshots {
			snapshots[i].Free()
		}
	}()
	for i := range snapshots {
		desc, err := snapshots[i].GetXMLDesc(0)
		if err != nil {
			return err
		}
		if err := sources.addSnapshotXML(desc); err != nil {
			return err
		}
	}
	return nil
}

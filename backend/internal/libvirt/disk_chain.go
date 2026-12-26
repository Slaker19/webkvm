package libvirt

import (
	"cmp"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"webkvm/internal/backupstore"
	"webkvm/internal/fsutil"
	"webkvm/internal/sysutil"

	"libvirt.org/go/libvirt"
)

// diskLayer is one image of a disk's backing chain.
type diskLayer struct {
	path, format string
	snapshots    []string // kept inside the image
}

// diskChain is a file-backed disk and its images, the active one first.
type diskChain struct {
	target string
	layers []diskLayer
}

// diskChains returns the file-backed disks of a domain. Every backing file must
// be in the pool of its disk or among the cached base images.
func (c *Connector) diskChains(dom *libvirt.Domain, xmlDesc string) ([]diskChain, error) {
	// libvirt may not know yet the overlay of a recent snapshot, and then not
	// tell its pool either.
	pool := c.diskPoolOfDomain(dom)
	_ = c.RefreshPool(pool)
	formats, err := diskFormats(xmlDesc)
	if err != nil {
		return nil, err
	}
	var chains []diskChain
	for _, d := range c.parseDisksFiltered(xmlDesc, true) {
		if d.Device != "disk" || d.Type != "file" || d.Source == "" {
			continue
		}
		dir, err := c.GetPoolPath(cmp.Or(d.Pool, pool))
		if err != nil {
			return nil, fmt.Errorf("resolve pool path: %w", err)
		}
		roots := []string{dir}
		if c.cfg != nil && c.cfg.DataDir != "" {
			roots = append(roots, filepath.Join(c.cfg.DataDir, "base-images"))
		}
		layers, err := imageLayers(d.Source, formats[d.Source], roots)
		if err != nil {
			return nil, fmt.Errorf("backing chain of %s: %w", d.Source, err)
		}
		chains = append(chains, diskChain{target: d.Target, layers: layers})
	}
	return chains, nil
}

// chainImages lists every image of the chains.
func chainImages(chains []diskChain) (paths []string) {
	for _, d := range chains {
		for _, l := range d.layers {
			paths = append(paths, l.path)
		}
	}
	return paths
}

func diskFormats(xmlDesc string) (map[string]string, error) {
	var dom struct {
		Disks []struct {
			Driver struct {
				Type string `xml:"type,attr"`
			} `xml:"driver"`
			Source struct {
				File string `xml:"file,attr"`
			} `xml:"source"`
		} `xml:"devices>disk"`
	}
	if err := xml.Unmarshal([]byte(xmlDesc), &dom); err != nil {
		return nil, fmt.Errorf("parse disks: %w", err)
	}
	formats := map[string]string{}
	for _, d := range dom.Disks {
		formats[d.Source.File] = d.Driver.Type
	}
	return formats, nil
}

// imageLayers lists active and its backing files. Only a qcow2 disk has them:
// the content of a raw one belongs to the guest, which could imitate a header.
func imageLayers(active, format string, roots []string) ([]diskLayer, error) {
	if format != "qcow2" {
		return []diskLayer{{path: active, format: format}}, nil
	}
	out, err := sysutil.DefaultRunner.RunWithTimeout("qemu-img", 15*time.Second,
		"info", "-U", "--backing-chain", "--output=json", "-f", format, "--", active)
	if err != nil {
		return nil, fmt.Errorf("qemu-img backing chain: %w", err)
	}
	var chain []struct {
		Filename  string `json:"filename"`
		Format    string `json:"format"`
		Snapshots []struct {
			Name string `json:"name"`
		} `json:"snapshots"`
	}
	if err := json.Unmarshal(out, &chain); err != nil {
		return nil, fmt.Errorf("parse backing chain: %w", err)
	}
	if len(chain) == 0 || filepath.Clean(chain[0].Filename) != filepath.Clean(active) {
		return nil, errors.New("invalid backing chain root")
	}
	layers := make([]diskLayer, 0, len(chain))
	for i, l := range chain {
		layer := diskLayer{path: active, format: l.Format}
		if i > 0 {
			if layer.path, err = fsutil.ResolveInRoots(l.Filename, roots); err != nil {
				return nil, fmt.Errorf("base image %s: %w", l.Filename, err)
			}
		}
		for _, s := range l.Snapshots {
			layer.snapshots = append(layer.snapshots, s.Name)
		}
		layers = append(layers, layer)
	}
	return layers, nil
}

// snapshotDef is what matters of a <domainsnapshot> to archive it.
type snapshotDef struct {
	name, xml string
	// disks maps the target of each disk in the snapshot to "internal" or
	// "external".
	disks map[string]string
	// sources maps targets to the image in use when the snapshot was taken.
	// An external snapshot leaves that image untouched from then on.
	sources map[string]string
}

func parseSnapshotDef(desc string) (snapshotDef, error) {
	var x struct {
		Name  string `xml:"name"`
		Disks []struct {
			Name string `xml:"name,attr"`
			Kind string `xml:"snapshot,attr"`
		} `xml:"disks>disk"`
		DomainDisks []struct {
			Source struct {
				File string `xml:"file,attr"`
			} `xml:"source"`
			Target struct {
				Dev string `xml:"dev,attr"`
			} `xml:"target"`
		} `xml:"domain>devices>disk"`
	}
	if err := xml.Unmarshal([]byte(desc), &x); err != nil {
		return snapshotDef{}, fmt.Errorf("parse snapshot: %w", err)
	}
	def := snapshotDef{name: x.Name, xml: desc, disks: map[string]string{}, sources: map[string]string{}}
	for _, d := range x.Disks {
		if d.Kind == "internal" || d.Kind == "external" {
			def.disks[d.Name] = d.Kind
		}
	}
	for _, d := range x.DomainDisks {
		def.sources[d.Target.Dev] = d.Source.File
	}
	return def, nil
}

// planSnapshots decides which layers and snapshots go into an archive. The
// archive format holds one chain, under the first disk:
//
//	_base <- overlay of each external snapshot <- active disk
//
// A chain with other layers in the middle has them merged into _base. Whatever
// does not fit is left out, and the disks are then archived as single images.
func planSnapshots(disks []diskChain, snaps []snapshotDef) backupstore.SnapshotSet {
	var set backupstore.SnapshotSet
	deep := slices.IndexFunc(disks, func(d diskChain) bool { return len(d.layers) > 1 })
	if deep > 0 || deep == 0 && slices.ContainsFunc(disks[1:], func(d diskChain) bool { return len(d.layers) > 1 }) {
		for _, d := range disks {
			if len(d.layers) > 1 {
				set.FlattenDisks = append(set.FlattenDisks, d.layers[0].path)
			}
		}
		for _, s := range snaps {
			set.Omitted = append(set.Omitted, s.name)
		}
		return set
	}

	overlay := map[string]string{} // external snapshot -> image on top of it
	if deep == 0 {
		target, layers := disks[0].target, disks[0].layers
		base := 0
		for base+1 < len(layers) {
			i := slices.IndexFunc(snaps, func(s snapshotDef) bool {
				return len(s.disks) == 1 && s.disks[target] == "external" && samePath(s.sources[target], layers[base+1].path)
			})
			if i < 0 {
				break
			}
			overlay[snaps[i].name] = layers[base].path
			base++
		}
		if base == 0 {
			base = 1 // only images the disk was created from
		}
		b := backupstore.SnapshotBackup{Name: "_base", VolumePath: layers[base].path}
		if base < len(layers)-1 || layers[base].format != "qcow2" {
			b.Flatten = layers[base].format
		}
		set.Snapshots = append(set.Snapshots, b)
	}
	for _, s := range snaps {
		vol, chained := overlay[s.name]
		if chained && vol == disks[0].layers[0].path {
			vol = "" // archived as the disk
		}
		if !chained && !insideDisks(disks, s) {
			set.Omitted = append(set.Omitted, s.name)
			continue
		}
		set.Snapshots = append(set.Snapshots, backupstore.SnapshotBackup{Name: s.name, DomainSnapshotXML: s.xml, VolumePath: vol})
	}
	return set
}

// insideDisks reports whether the active images hold the whole snapshot.
func insideDisks(disks []diskChain, s snapshotDef) bool {
	for target, kind := range s.disks {
		i := slices.IndexFunc(disks, func(d diskChain) bool { return d.target == target })
		if i < 0 || kind != "internal" || !slices.Contains(disks[i].layers[0].snapshots, s.name) {
			return false
		}
	}
	return len(s.disks) > 0
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if ra, err := filepath.EvalSymlinks(a); err == nil {
		a = ra
	}
	if rb, err := filepath.EvalSymlinks(b); err == nil {
		b = rb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

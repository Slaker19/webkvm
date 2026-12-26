package libvirt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"libvirt.org/go/libvirt"

	"webkvm/internal/netfile"
	"webkvm/internal/sysutil"
)

// A linked clone is a qcow2 overlay whose backing file is another
// image. The dependency is recorded inside the overlay's own header,
// not in any VM definition, so the attachment guards used elsewhere
// ("is this volume attached to a VM?") cannot see it: the disk attached
// to the VM is the overlay, never the image underneath.
//
// Deleting or moving that image leaves every overlay built on it
// unopenable — the clone does not degrade, it simply stops existing.
// Templates instantiated as linked clones, appliances deployed
// copy-on-write and cached base images are all backed this way, so the
// paths that destroy or relocate a file have to ask who depends on it
// first.

// ErrBackingCheckUnavailable is returned when the dependency question
// could not be answered, because a pool cannot be looked into or qemu-img
// is missing. It is deliberately not "no dependants": the guard exists to
// prevent silent data loss, so a check that cannot run must block the
// destructive path rather than wave it through.
var ErrBackingCheckUnavailable = errors.New("cannot determine whether other disks, such as those of linked clones, are built on this image")

// backingDependents returns the images across dirs whose backing file
// is target, as display names.
//
// Detection shells out to qemu-img rather than parsing qcow2 headers
// here: the header layout is qemu's business, and an image can chain
// through several levels. A file qemu-img cannot read is skipped rather
// than treated as a dependant — a corrupt unrelated image must not make
// an unrelated delete impossible.
func backingDependents(target string, dirs []string) ([]string, error) {
	paths, err := backingDependentPaths(dirs, target)
	for i := range paths {
		paths[i] = filepath.Base(paths[i])
	}
	sort.Strings(paths)
	return paths, err
}

func backingDependentPaths(dirs []string, targets ...string) ([]string, error) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		return nil, fmt.Errorf("%w: qemu-img is not available", ErrBackingCheckUnavailable)
	}
	wanted := map[string]bool{}
	for _, target := range targets {
		if abs, err := filepath.Abs(target); err == nil {
			target = abs
		}
		wanted[target] = true
	}

	// Gather the candidates first, then probe them concurrently: each
	// probe is a process spawn, and a populated pool has hundreds of
	// images. Done in series this turns a delete into a visible stall.
	seen := map[string]bool{}
	var cands []string
	var unread error
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !netfile.Answered(err) {
				unread = fmt.Errorf("%w: %w", ErrBackingCheckUnavailable, err)
			}
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			cand := filepath.Join(dir, e.Name())
			if wanted[cand] || seen[cand] {
				continue
			}
			// Only a qcow2 can carry a backing file, and the magic
			// number is the only reliable way to know that: libvirt
			// volumes are frequently named without any extension at
			// all, and a ".img" is as likely to be raw as qcow2.
			if !isQcow2(cand) {
				continue
			}
			seen[cand] = true
			cands = append(cands, cand)
		}
	}

	found := make([]string, len(cands))
	errs := make([]error, len(cands))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, cand := range cands {
		wg.Add(1)
		go func(i int, cand string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			backing, err := backingFileOf(cand)
			if errs[i] = err; wanted[backing] {
				found[i] = cand
			}
		}(i, cand)
	}
	wg.Wait()

	var out []string
	for _, name := range found {
		if name != "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	if err := errors.Join(errs...); err != nil {
		unread = fmt.Errorf("%w: %w", ErrBackingCheckUnavailable, err)
	}
	return out, unread
}

// isQcow2 reports whether the file starts with the qcow2 magic number.
// Cheap enough to run on every file in a pool, and it keeps the process
// spawns to the images that could actually have a backing file.
func isQcow2(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return false
	}
	return magic == [4]byte{'Q', 'F', 'I', 0xfb}
}

// backingFileOf returns the absolute backing file path recorded in an
// image's header, or "" when it has none or the image is not valid. It is
// an error if the image cannot be read now.
func backingFileOf(path string) (string, error) {
	// qemu-img can block on a network-backed pool, and this runs in a
	// loop over a whole directory, so it gets a deadline.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := sysutil.Stdout(ctx, "qemu-img", "info", "--output=json", "--force-share", path)
	if ctx.Err() != nil {
		return "", poolDown(path, nil)
	}
	if err != nil {
		return "", nil
	}
	var info struct {
		BackingFilename string `json:"backing-filename"`
		FullBacking     string `json:"full-backing-filename"`
	}
	if json.Unmarshal(out, &info) != nil {
		return "", nil
	}
	b := info.FullBacking
	if b == "" {
		b = info.BackingFilename
	}
	if b == "" {
		return "", nil
	}
	if !filepath.IsAbs(b) {
		b = filepath.Join(filepath.Dir(path), b)
	}
	return filepath.Clean(b), nil
}

// BackingDependents reports which images are layered on top of the
// volume, as display names. Empty means the volume can be removed or
// relocated without breaking anything else.
//
// Every disk pool is searched, not just the volume's own: a linked
// clone can perfectly well live in a different pool from the image it
// is backed by.
func (c *Connector) BackingDependents(poolName, volName string) ([]string, error) {
	vol, err := c.GetStorageVolume(poolName, volName)
	if err != nil {
		return nil, err
	}
	if vol.Path == "" {
		return nil, nil
	}
	return c.BackingDependentsOfPath(vol.Path)
}

// BackingDependentsOfPath answers the same question for a file that is
// not a pool volume — an image cached outside any pool, for instance.
func (c *Connector) BackingDependentsOfPath(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	paths, err := c.builtOn(path)
	for i := range paths {
		paths[i] = filepath.Base(paths[i])
	}
	return paths, err
}

// builtOn returns the images of every storage pool whose backing file is one
// of these, so clones that live in a different pool from the image they are
// backed by are found — which is the normal arrangement when an operator
// keeps templates on one disk and instances on another. If a pool cannot be
// looked into it is an error, with what the others have.
func (c *Connector) builtOn(images ...string) ([]string, error) {
	dirs, down := c.poolDirs()
	found, err := backingDependentPaths(dirs, images...)
	if err == nil && down != nil {
		err = fmt.Errorf("%w: %w", ErrBackingCheckUnavailable, down)
	}
	return c.notRaw(found), err
}

// notRaw removes the images that a VM has as raw. What they hold belongs to its
// guest, which could write there that they are built on the disk of another VM.
func (c *Connector) notRaw(images []string) []string {
	conn := c.Get()
	if len(images) == 0 || conn == nil {
		return images
	}
	domains, err := conn.ListAllDomains(0)
	if err != nil {
		return images
	}
	raw := map[string]bool{}
	for i := range domains {
		if desc, err := domains[i].GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE); err == nil {
			for _, d := range domainDisks(desc) {
				if d.format == "raw" {
					raw[filepath.Clean(d.path)] = true
				}
			}
		}
		_ = domains[i].Free()
	}
	return slices.DeleteFunc(images, func(image string) bool { return raw[filepath.Clean(image)] })
}

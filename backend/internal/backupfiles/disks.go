package backupfiles

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"webkvm/internal/sysutil"
)

// LookGuestfish finds guestfish; a variable for tests.
var LookGuestfish = func() error {
	for _, dir := range []string{"/usr/bin", "/usr/local/bin", "/bin"} {
		if fi, err := os.Stat(filepath.Join(dir, "guestfish")); err == nil && !fi.IsDir() {
			return nil
		}
	}
	return ErrNoGuestfs
}

type diskRef struct{ file, format string }

// domainDisks lists the disks of the domain with their declared format. The
// format is never probed: a raw disk is written by the guest, which could
// fake an image header that names a file of the host.
func domainDisks(desc []byte) ([]diskRef, error) {
	var domain struct {
		Disks []struct {
			Device string `xml:"device,attr"`
			Driver struct {
				Type string `xml:"type,attr"`
			} `xml:"driver"`
			Source struct {
				File string `xml:"file,attr"`
			} `xml:"source"`
		} `xml:"devices>disk"`
	}
	if err := xml.Unmarshal(desc, &domain); err != nil {
		return nil, fmt.Errorf("read domain.xml: %w", err)
	}
	var out []diskRef
	for _, d := range domain.Disks {
		if (d.Device != "" && d.Device != "disk") || d.Source.File == "" {
			continue
		}
		if d.Driver.Type != "raw" && d.Driver.Type != "qcow2" {
			continue
		}
		out = append(out, diskRef{filepath.Base(d.Source.File), d.Driver.Type})
	}
	return out, nil
}

// openDisks stages the images that follow domain.xml in the archive, links
// their backing chains to the staged copies and opens them.
func openDisks(ctx context.Context, s *tarStream, desc []byte, dir string, runner sysutil.CommandRunner) (Tree, error) {
	if err := LookGuestfish(); err != nil {
		return nil, err
	}
	disks, err := domainDisks(desc)
	if err != nil {
		return nil, err
	}
	if len(disks) == 0 {
		return nil, ErrUnsupported
	}
	images := filepath.Join(dir, "images")
	if err := os.MkdirAll(images, 0o700); err != nil {
		return nil, err
	}
	staged := map[string]string{} // base name -> staged file
	for n := 0; ; n++ {
		hdr, err := s.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read archive: %w", err)
		}
		member := strings.TrimPrefix(path.Clean("/"+hdr.Name), "/")
		isDisk := path.Dir(member) == "disks"
		isLayer := strings.HasPrefix(member, "snapshots/") && strings.Count(member, "/") == 2
		if hdr.FileInfo().Mode().IsRegular() && (isDisk || isLayer) {
			base := path.Base(member)
			if staged[base] != "" && !isDisk {
				continue
			}
			// Our own names: the archive never chooses a path.
			dest := filepath.Join(images, strconv.Itoa(n)+".img")
			if err := copySparse(ctx, dest, s); err != nil {
				return nil, fmt.Errorf("stage %s: %w", base, err)
			}
			staged[base] = dest
		}
	}
	var open []diskRef
	for _, d := range disks {
		file := staged[d.file]
		if file == "" {
			continue // left out of the backup; the rest can still be read
		}
		if d.format == "qcow2" {
			if err := relinkChain(ctx, runner, file, staged, 0); err != nil {
				return nil, fmt.Errorf("disk %s: %w", d.file, err)
			}
		}
		open = append(open, diskRef{file, d.format})
	}
	if len(open) == 0 {
		return nil, ErrUnsupported
	}
	return startGuestfish(ctx, open, dir, runner)
}

// relinkChain points the backing file of a staged qcow2, and of every layer
// under it, to the staged copy. A layer that is not in the archive is an
// error: the path in the header belongs to the live host.
func relinkChain(ctx context.Context, runner sysutil.CommandRunner, file string, staged map[string]string, depth int) error {
	if depth > 64 {
		return errors.New("backing chain too long")
	}
	out, err := runner.Run(ctx, "qemu-img", "info", "-f", "qcow2", "--output=json", file)
	if err != nil {
		return fmt.Errorf("qemu-img info: %w: %s", err, strings.TrimSpace(string(out)))
	}
	var info struct {
		Backing  string `json:"backing-filename"`
		Format   string `json:"backing-filename-format"`
		Specific struct {
			Data struct {
				DataFile string `json:"data-file"`
			} `json:"data"`
		} `json:"format-specific"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return fmt.Errorf("qemu-img info: %w", err)
	}
	if info.Specific.Data.DataFile != "" {
		return errors.New("images with an external data file are not supported")
	}
	if info.Backing == "" {
		return nil
	}
	parent := staged[filepath.Base(info.Backing)]
	if parent == "" || parent == file {
		return fmt.Errorf("its base image %s is not in the backup", filepath.Base(info.Backing))
	}
	if info.Format != "raw" && info.Format != "qcow2" {
		return errors.New("the format of its base image is not recorded")
	}
	if out, err := runner.Run(ctx, "qemu-img", "rebase", "-u", "-f", "qcow2", "-F", info.Format, "-b", parent, file); err != nil {
		return fmt.Errorf("qemu-img rebase: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if info.Format == "raw" {
		return nil
	}
	return relinkChain(ctx, runner, parent, staged, depth+1)
}

// guestTree talks to a guestfish that stays running with the disks open.
type guestTree struct {
	runner  sysutil.CommandRunner
	pid     string
	errPath string
	mu      sync.Mutex // guestfish serves one command at a time
	closed  bool
}

var guestfishPID = regexp.MustCompile(`GUESTFISH_PID=([0-9]+);`)

func startGuestfish(ctx context.Context, disks []diskRef, dir string, runner sysutil.CommandRunner) (*guestTree, error) {
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	t := &guestTree{runner: runner, errPath: filepath.Join(dir, "guestfish.err")}
	// guestfish --listen goes to the background keeping its stderr, which
	// would hold our pipe open for ever: sh sends it to a file. Every value is
	// an argument, none is part of the script.
	args := []string{
		"-c", `exec "$@" 2>"$0" </dev/null`, t.errPath,
		"env", "LIBGUESTFS_BACKEND=direct", "LIBGUESTFS_CACHEDIR=" + tmp, "LIBGUESTFS_TMPDIR=" + tmp,
		"guestfish", "--listen", "--ro",
	}
	for _, d := range disks {
		args = append(args, "--format="+d.format, "-a", d.file)
	}
	out, err := runner.Run(ctx, "sh", args...)
	m := guestfishPID.FindSubmatch(out)
	if err != nil || m == nil {
		msg, _ := os.ReadFile(t.errPath)
		return nil, fmt.Errorf("start guestfish: %v: %s", err, strings.TrimSpace(string(msg)))
	}
	t.pid = string(m[1])
	if err := t.mount(ctx); err != nil {
		t.Close()
		return nil, err
	}
	return t, nil
}

// cmd runs one guestfish command. The leading dash keeps the server alive
// when the command fails; failures are then read from its error file.
func (t *guestTree) cmd(ctx context.Context, name string, args ...string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return "", errors.New("this backup is closed")
	}
	var before int64
	if fi, err := os.Stat(t.errPath); err == nil {
		before = fi.Size()
	}
	out, err := t.runner.Run(ctx, "guestfish", append([]string{"--remote=" + t.pid, "--", "-" + name}, args...)...)
	if err != nil {
		return "", fmt.Errorf("guestfish %s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	if log, rerr := os.ReadFile(t.errPath); rerr == nil && int64(len(log)) > before {
		if msg := string(log[before:]); strings.Contains(msg, "libguestfs: error:") {
			return "", fmt.Errorf("guestfish %s: %s", name, strings.TrimSpace(msg))
		}
	}
	return string(out), nil
}

// systemPoint is the folder of the guest's own tree when there is more to show.
const systemPoint = "/system"

type mountPoint struct{ point, dev string }

// mount shows the guest as it sees itself when an operating system is found.
// Filesystems it does not mount by itself (a data disk missing from its fstab,
// a second Windows drive) go next to it, each in a folder with the name of its
// device; without a system, that is all there is.
func (t *guestTree) mount(ctx context.Context) error {
	if _, err := t.cmd(ctx, "run"); err != nil {
		return err
	}
	out, err := t.cmd(ctx, "list-filesystems")
	if err != nil {
		return err
	}
	var all []string
	for _, line := range strings.Split(out, "\n") {
		dev, kind, ok := strings.Cut(strings.TrimSpace(line), ": ")
		if ok && kind != "swap" && kind != "unknown" && !strings.HasPrefix(kind, "crypto") {
			all = append(all, dev)
		}
	}
	if system := t.system(ctx); len(system) > 0 {
		rest := slices.DeleteFunc(slices.Clone(all), func(dev string) bool {
			return slices.ContainsFunc(system, func(m mountPoint) bool { return blockDevice(m.dev) == blockDevice(dev) })
		})
		prefix := ""
		if len(rest) > 0 {
			prefix = systemPoint
			_, err = t.cmd(ctx, "mkmountpoint", prefix)
		}
		if err == nil && t.mountSystem(ctx, prefix, system) {
			if len(rest) > 0 {
				t.mountEach(ctx, rest)
			}
			return nil
		}
		_, _ = t.cmd(ctx, "umount-all")
		if prefix != "" {
			_, _ = t.cmd(ctx, "rmmountpoint", prefix)
		}
	}
	if t.mountEach(ctx, all) == 0 {
		return ErrNoFilesystem
	}
	return nil
}

// blockDevice is the device of a filesystem: btrfs subvolumes, written
// "btrfsvol:/dev/sda2/home", share one.
func blockDevice(dev string) string {
	vol, ok := strings.CutPrefix(dev, "btrfsvol:")
	if !ok {
		return dev
	}
	parts := strings.SplitN(vol, "/", 4) // "", "dev", "sda2", "home"
	return strings.Join(parts[:min(len(parts), 3)], "/")
}

func (t *guestTree) mountEach(ctx context.Context, devs []string) (mounted int) {
	for _, dev := range devs {
		name := strings.TrimPrefix(strings.TrimPrefix(dev, "btrfsvol:"), "/dev/")
		point := "/" + strings.ReplaceAll(name, "/", "-")
		if _, err := t.cmd(ctx, "mkmountpoint", point); err != nil {
			continue
		}
		if _, err := t.cmd(ctx, "mount-ro", dev, point); err != nil {
			_, _ = t.cmd(ctx, "rmmountpoint", point)
			continue
		}
		mounted++
	}
	return mounted
}

// system returns what the only operating system of the disks mounts, "/"
// first, or nothing when there is none or more than one.
func (t *guestTree) system(ctx context.Context) []mountPoint {
	out, err := t.cmd(ctx, "inspect-os")
	roots := strings.Fields(out)
	if err != nil || len(roots) != 1 {
		return nil
	}
	if out, err = t.cmd(ctx, "inspect-get-mountpoints", roots[0]); err != nil {
		return nil
	}
	var list []mountPoint
	for _, line := range strings.Split(out, "\n") {
		if point, dev, ok := strings.Cut(strings.TrimSpace(line), ": "); ok && strings.HasPrefix(point, "/") {
			list = append(list, mountPoint{point, dev})
		}
	}
	slices.SortFunc(list, func(a, b mountPoint) int { return len(a.point) - len(b.point) })
	if len(list) == 0 || list[0].point != "/" {
		return nil
	}
	return list
}

func (t *guestTree) mountSystem(ctx context.Context, prefix string, system []mountPoint) bool {
	for i, m := range system {
		if _, err := t.cmd(ctx, "mount-ro", m.dev, cmp.Or(strings.TrimSuffix(prefix+m.point, "/"), "/")); err != nil && i == 0 {
			return false
		}
	}
	return true
}

// parseStructs splits the list-of-structs output of guestfish. A value may
// contain line breaks; it ends at the next field or at the closing brace.
func parseStructs(out string) []map[string]string {
	var list []map[string]string
	var cur map[string]string
	last := ""
	for _, line := range strings.Split(out, "\n") {
		switch {
		case cur == nil:
			if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "= {") {
				cur, last = map[string]string{}, ""
			}
		case line == "}":
			list = append(list, cur)
			cur = nil
		default:
			key, value, ok := strings.Cut(strings.TrimPrefix(line, "  "), ": ")
			if ok && strings.HasPrefix(line, "  ") && last != "name" {
				cur[key], last = value, key
			} else if last != "" {
				cur[last] += "\n" + line
			}
		}
	}
	return list
}

func (t *guestTree) List(ctx context.Context, dir string) ([]Entry, bool, error) {
	dir, err := Clean(dir)
	if err != nil {
		return nil, false, err
	}
	if isDir, err := t.isDir(ctx, dir); err != nil {
		return nil, false, err
	} else if !isDir {
		return nil, false, ErrNotFound
	}
	out, err := t.cmd(ctx, "readdir", dir)
	if err != nil {
		return nil, false, err
	}
	list := []Entry{}
	for _, d := range parseStructs(out) {
		name := d["name"]
		if name == "" || name == "." || name == ".." {
			continue
		}
		e := Entry{Name: name, Size: -1, Type: TypeOther}
		switch d["ftyp"] {
		case "d":
			e.Type, e.Size = TypeDir, 0
		case "r":
			e.Type = TypeFile
		case "l":
			e.Type = TypeLink
		}
		list = append(list, e)
	}
	slices.SortFunc(list, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	truncated := len(list) > MaxEntries
	if truncated {
		list = list[:MaxEntries]
	}
	return list, truncated, t.stat(ctx, dir, list)
}

// stat fills size and date, a few hundred names at a time.
func (t *guestTree) stat(ctx context.Context, dir string, list []Entry) error {
	const batch = 250
	for start := 0; start < len(list); start += batch {
		part := list[start:min(start+batch, len(list))]
		var names []string
		var at []int
		for i, e := range part {
			// guestfish has no way to write a quote inside a quoted name:
			// such a file is listed without its size.
			if !strings.Contains(e.Name, "'") {
				names, at = append(names, "'"+e.Name+"'"), append(at, i)
			}
		}
		if len(names) == 0 {
			continue
		}
		out, err := t.cmd(ctx, "lstatnslist", dir, strings.Join(names, " "))
		if err != nil {
			return err
		}
		stats := parseStructs(out)
		if len(stats) != len(at) {
			continue
		}
		for i, st := range stats {
			if st["st_ino"] == "-1" {
				continue
			}
			e := &part[at[i]]
			e.Modified, _ = strconv.ParseInt(st["st_mtime_sec"], 10, 64)
			if e.Type != TypeDir {
				if n, err := strconv.ParseInt(st["st_size"], 10, 64); err == nil {
					e.Size = n
				}
			}
		}
	}
	return nil
}

func (t *guestTree) isDir(ctx context.Context, p string) (bool, error) {
	out, err := t.cmd(ctx, "is-dir", p)
	return strings.TrimSpace(out) == "true", err
}

func (t *guestTree) Fetch(ctx context.Context, name, dest string) (bool, error) {
	p, err := Clean(name)
	if err != nil {
		return false, err
	}
	isDir, err := t.isDir(ctx, p)
	if err != nil {
		return false, err
	}
	if isDir {
		// Bytes in use below the directory, in KiB.
		if out, err := t.cmd(ctx, "du", p); err == nil {
			kib, _ := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
			if err := checkFree(filepath.Dir(dest), kib<<10); err != nil {
				return true, err
			}
		}
		_, err = t.cmd(ctx, "tar-out", p, dest)
		return true, err
	}
	out, err := t.cmd(ctx, "is-file", p)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(out) != "true" {
		return false, ErrNotFound
	}
	if out, err = t.cmd(ctx, "filesize", p); err != nil {
		return false, err
	}
	size, _ := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err := checkFree(filepath.Dir(dest), size); err != nil {
		return false, err
	}
	_, err = t.cmd(ctx, "download", p, dest)
	return false, err
}

func (t *guestTree) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = true
	// A server still busy with a cancelled download does not answer.
	if _, err := t.runner.RunWithTimeout("guestfish", 10*time.Second, "--remote="+t.pid, "--", "exit"); err != nil {
		_, _ = t.runner.RunWithTimeout("kill", 5*time.Second, t.pid)
	}
}

// NeedsArchive is false: the disks were copied out of it.
func (t *guestTree) NeedsArchive() bool { return false }

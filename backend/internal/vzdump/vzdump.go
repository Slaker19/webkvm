// Package vzdump provides read and write support for the Proxmox VE
// vzdump backup format for LXC containers (file-level storages).
//
// # Proxmox vzdump LXC format
//
// When Proxmox backs up a container to a file-level storage it produces a
// tar archive (optionally compressed with gzip, lzo or zstd) whose layout is:
//
//	./rootfs/               ← full container root filesystem
//	./etc/vzdump/pct.conf   ← Proxmox CT configuration (pct.conf syntax)
//	./etc/vzdump/pct.fw     ← firewall rules (optional, may be absent)
//
// The archive name follows the pattern:
//
//	vzdump-lxc-<vmid>-<YYYY_MM_DD-HH_MM_SS>.tar[.gz|.lzo|.zst]
//
// # Incus backup format
//
// Incus (and the LXD it forked from) produces a tar archive where the
// root tarball contains:
//
//	backup.yaml             ← YAML metadata (instance config, profiles …)
//	index.yaml              ← backup manifest
//	rootfs.squashfs         ← container rootfs as a SquashFS image (most
//	                          storages), OR
//	rootfs/                 ← plain directory tree (dir-backed pools)
//
// # Conversion strategy
//
// Proxmox → Incus (Import):
//  1. Walk the vzdump tar looking for ./etc/vzdump/pct.conf (proof of
//     format) and ./rootfs/ entries.
//  2. Build a minimal backup.yaml + index.yaml from the pct.conf.
//  3. Re-pack rootfs as rootfs/ directory entries (plain dir format, which
//     Incus accepts regardless of storage driver) plus the two YAML files
//     into a new tar.
//  4. Hand the resulting tar file path to IncusBackend.ImportDomain().
//
// Incus → Proxmox (Export):
//  1. Receive the raw Incus backup stream (from ExportDomain), save to a
//     tmpfile.
//  2. Detect rootfs format: squashfs blob OR rootfs/ directory tree.
//     - squashfs: expand with unsquashfs into a tempdir.
//     - dir: extract rootfs/ entries directly.
//  3. Build backup.yaml-derived pct.conf (name, CPU, memory).
//  4. Write final tar.zst with ./rootfs/... + ./etc/vzdump/pct.conf to w.
package vzdump

import (
	"archive/tar"
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"go.yaml.in/yaml/v3"
)

// Limits for untrusted vzdump archives (audit #24). The converter buffers
// regular entries in memory, so these also bound its footprint.
const (
	maxPctConfBytes   = 1 << 20
	maxRootEntryBytes = 2 << 30
	maxRootTotalBytes = 4 << 30
)

// readLimited reads at most max bytes from r and fails if more are available.
func readLimited(r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("entry exceeds %d bytes", max)
	}
	return b, nil
}

// IsVzdumpLXC reports whether the reader looks like a vzdump LXC backup
// (compressed or not). It probes for the magic bytes of gzip / lzo / zstd
// and then peeks at the first few tar entries looking for
// ./etc/vzdump/pct.conf or a ./rootfs/ entry. The reader position is
// restored (buffered) so the caller can still read the full archive.
//
// tarPath must be an already-written file on disk (not a stream); we
// re-open it so the magic-byte check does not disturb the caller's reader.
func IsVzdumpLXC(tarPath string) (bool, error) {
	f, err := os.Open(tarPath)
	if err != nil {
		return false, err
	}
	defer f.Close()

	br := bufio.NewReaderSize(f, 4096)
	head, _ := br.Peek(4)

	var r io.Reader = br
	if len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b {
		// gzip
		gz, err := newGzipReader(r)
		if err != nil {
			return false, nil
		}
		defer gz.Close()
		r = gz
	} else if len(head) >= 4 && head[0] == 0x28 && head[1] == 0xb5 && head[2] == 0x2f && head[3] == 0xfd {
		// zstd
		dec, err := zstd.NewReader(r)
		if err != nil {
			return false, nil
		}
		defer dec.Close()
		r = dec
	} else if len(head) >= 4 && head[0] == 0x89 && head[1] == 0x4c && head[2] == 0x5a && head[3] == 0x4f {
		// lzo — we cannot decompress lzo in pure Go; treat as unknown
		return false, nil
	}

	tr := tar.NewReader(r)
	for i := 0; i < 40; i++ {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		name := filepath.ToSlash(hdr.Name)
		name = strings.TrimPrefix(name, "./")
		if name == "etc/vzdump/pct.conf" || strings.HasPrefix(name, "rootfs/") {
			return true, nil
		}
		// Proxmox vzdump LXC: files are at root level (./bin, ./lib, ./etc/...)
		// with ./etc/vzdump/pct.conf as the config marker.
		if strings.HasPrefix(name, "etc/vzdump/") {
			return true, nil
		}
	}
	return false, nil
}

// ImportFromProxmox converts a vzdump LXC archive (at srcPath, already
// decompressed or still compressed with gzip/zstd) into an Incus-compatible
// backup tar file and writes it to destPath.
//
// The resulting tar has the layout expected by
// IncusBackend.ImportDomain / CreateInstanceFromBackup:
//
//	backup.yaml
//	index.yaml
//	rootfs/       ← all ./rootfs/ entries from the vzdump, paths stripped
//
// newName is used as the instance name in backup.yaml (Incus will set it
// again on import if the caller passes a name; we put it here as a hint).
// NetMode selects what happens to the first NIC's addressing on import.
type NetMode string

const (
	// NetKeep leaves the container's own configuration untouched.
	NetKeep NetMode = "keep"
	// NetDHCP rewrites a static stanza to dhcp.
	NetDHCP NetMode = "dhcp"
	// NetStatic rewrites the address (and gateway) of the first NIC.
	NetStatic NetMode = "static"
)

// NetPlan is what the operator chose in the import dialog.
type NetPlan struct {
	Mode    NetMode
	Address string // CIDR, only for NetStatic
	Gateway string // optional
}

// NetReport says what was found and whether the inside config was rewritten.
type NetReport struct {
	Interface   string
	Addresses   []string // addresses found in the container before any change
	Changed     bool
	Unsupported string // reason the inside config could not be rewritten
}

func ImportFromProxmox(srcPath, destPath, newName, poolName string) error {
	// --- open source ---
	sf, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("vzdump: open source: %w", err)
	}
	defer sf.Close()

	br := bufio.NewReaderSize(sf, 1<<20)
	head, _ := br.Peek(4)

	var srcReader io.Reader = br
	if len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b {
		gz, err := newGzipReader(srcReader)
		if err != nil {
			return fmt.Errorf("vzdump: open gzip: %w", err)
		}
		defer gz.Close()
		srcReader = gz
	} else if len(head) >= 4 && head[0] == 0x28 && head[1] == 0xb5 && head[2] == 0x2f && head[3] == 0xfd {
		dec, err := zstd.NewReader(srcReader,
			zstd.WithDecoderMaxMemory(512<<20),
			zstd.WithDecoderMaxWindow(128<<20))
		if err != nil {
			return fmt.Errorf("vzdump: open zstd: %w", err)
		}
		defer dec.Close()
		srcReader = dec
	}

	// --- read pct.conf + filesystem entries from the vzdump tar ---
	// Proxmox vzdump LXC layout:
	//   ./etc/vzdump/pct.conf   ← CT config
	//   ./etc/vzdump/pct.fw     ← firewall rules (optional)
	//   ./bin, ./lib, ./etc/... ← filesystem entries AT ROOT LEVEL (no rootfs/ prefix)
	type rootEntry struct {
		hdr  *tar.Header
		data []byte
	}
	var pctConf string
	var rootEntries []rootEntry
	var buffered int64

	srcTar := tar.NewReader(srcReader)
	for {
		hdr, err := srcTar.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("vzdump: iterate tar: %w", err)
		}

		clean := filepath.ToSlash(hdr.Name)
		clean = strings.TrimPrefix(clean, "./")

		// Security: prevent path traversal attacks escaping rootfs or overwriting backup metadata.
		cleanedPath := filepath.Clean(clean)
		if strings.HasPrefix(cleanedPath, "../") || cleanedPath == ".." || filepath.IsAbs(cleanedPath) {
			return fmt.Errorf("vzdump: path traversal detected in archive entry %q", hdr.Name)
		}

		// Extract pct.conf
		if clean == "etc/vzdump/pct.conf" {
			raw, rerr := readLimited(srcTar, maxPctConfBytes)
			if rerr != nil {
				return fmt.Errorf("vzdump: pct.conf: %w", rerr)
			}
			pctConf = string(raw)
			continue
		}

		// Skip etc/vzdump/pct.fw and other vzdump metadata
		if strings.HasPrefix(clean, "etc/vzdump/") {
			_, _ = io.Copy(io.Discard, srcTar)
			continue
		}

		// Skip the root directory entry itself
		if clean == "" || clean == "." {
			continue
		}

		// Two possible layouts:
		// 1) Proxmox vzdump: files at root (./bin, ./lib, ./etc/...) → add rootfs/ prefix
		// 2) Already rootfs/: files under rootfs/ → strip rootfs/ prefix
		hdrCopy := *hdr
		if strings.HasPrefix(clean, "rootfs/") {
			hdrCopy.Name = strings.TrimPrefix(clean, "rootfs/")
		} else {
			hdrCopy.Name = clean
		}
		if hdrCopy.Name == "" {
			hdrCopy.Name = "."
		}

		// For hard links, update the link target to include backup/container/
		// prefix, because tar --strip-components=2 strips the same leading
		// components from both entry names AND hardlink targets.
		if hdrCopy.Linkname != "" && hdrCopy.Typeflag == tar.TypeLink {
			link := hdrCopy.Linkname
			if !strings.HasPrefix(clean, "rootfs/") {
				// Original layout (Proxmox): files at root. We add rootfs/ prefix.
				// Link targets like ./usr/bin/perl need to become
				// backup/container/rootfs/usr/bin/perl so that after
				// --strip-components=2, tar resolves them to rootfs/usr/bin/perl.
				link = "backup/container/rootfs/" + strings.TrimPrefix(link, "./")
			} else {
				// Already under rootfs/: prepend backup/container/ so that
				// --strip-components=2 produces the correct relative path.
				link = "backup/container/" + link
			}
			hdrCopy.Linkname = link
		}

		var buf []byte
		if hdr.Typeflag == tar.TypeReg {
			// Entries are buffered in memory below, so bound both the
			// single entry and the running total (decompression bombs).
			if hdr.Size > maxRootEntryBytes || buffered+hdr.Size > maxRootTotalBytes {
				return fmt.Errorf("vzdump: archive too large to convert (entry %q, %d bytes)", hdr.Name, hdr.Size)
			}
			var rerr error
			buf, rerr = readLimited(srcTar, maxRootEntryBytes)
			if rerr != nil {
				return fmt.Errorf("vzdump: read %s: %w", hdr.Name, rerr)
			}
			buffered += int64(len(buf))
		}
		rootEntries = append(rootEntries, rootEntry{hdr: &hdrCopy, data: buf})
	}

	// --- parse pct.conf to enrich backup.yaml ---
	info := parsePctConf(pctConf)
	if newName != "" {
		info.name = newName
	}
	if info.name == "" {
		info.name = "imported-ct"
	}
	// Everything below ends up in YAML that Incus interprets: validate each
	// value instead of splicing raw text (audit #3).
	if err := info.sanitize(poolName); err != nil {
		return fmt.Errorf("vzdump: %w", err)
	}

	// --- write dest tar (plain, no compression — the caller wraps if needed) ---
	df, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("vzdump: create dest: %w", err)
	}
	defer df.Close()

	tw := tar.NewWriter(df)
	defer tw.Close()

	// backup/container/backup.yaml — Incus reads this for the container config
	backupYAML := buildBackupYAML(info, poolName)
	if err := writeTarString(tw, "backup/container/backup.yaml", backupYAML); err != nil {
		return err
	}

	// backup/index.yaml — Incus reads this first for metadata
	indexYAML := buildIndexYAML(info, poolName)
	if err := writeTarString(tw, "backup/index.yaml", indexYAML); err != nil {
		return err
	}

	// rootfs/ entries — Incus expects them under backup/container/
	for _, e := range rootEntries {
		hdr := *e.hdr
		hdr.Name = "backup/container/rootfs/" + hdr.Name
		if err := tw.WriteHeader(&hdr); err != nil {
			return fmt.Errorf("vzdump: write header %s: %w", hdr.Name, err)
		}
		if len(e.data) > 0 {
			if _, err := tw.Write(e.data); err != nil {
				return fmt.Errorf("vzdump: write data %s: %w", hdr.Name, err)
			}
		}
	}

	return tw.Close()
}

// ImportFromProxmoxWithNet is ImportFromProxmox plus the operator's network
// choice. The address is rewritten inside the container's own
// /etc/network/interfaces: Incus refuses ipv4.address on an unmanaged parent
// bridge, and a Proxmox container configures its address there anyway.
func ImportFromProxmoxWithNet(srcPath, destPath, newName, poolName string, plan NetPlan) (NetReport, error) {
	if plan.Mode == "" {
		plan.Mode = NetKeep
	}
	if plan.Mode == NetStatic {
		if _, _, err := net.ParseCIDR(plan.Address); err != nil {
			return NetReport{}, fmt.Errorf("vzdump: invalid static address %q", plan.Address)
		}
		if plan.Gateway != "" && net.ParseIP(plan.Gateway) == nil {
			return NetReport{}, fmt.Errorf("vzdump: invalid gateway %q", plan.Gateway)
		}
	}
	if err := ImportFromProxmox(srcPath, destPath, newName, poolName); err != nil {
		return NetReport{}, err
	}
	if plan.Mode == NetKeep {
		return detectConvertedAddresses(destPath)
	}
	return rewriteConvertedInterfaces(destPath, plan)
}

// firstNICName reads the converted backup.yaml and returns the first NIC's
// interface name, so the rewrite touches the same interface the operator saw.
func firstNICName(data []byte) string {
	var meta incusBackupMeta
	if yaml.Unmarshal(data, &meta) != nil || meta.Container == nil {
		return ""
	}
	names := make([]string, 0, len(meta.Container.Devices))
	for dev := range meta.Container.Devices {
		names = append(names, dev)
	}
	sort.Strings(names)
	for _, dev := range names {
		d := meta.Container.Devices[dev]
		if d["type"] != "nic" {
			continue
		}
		if n := d["name"]; n != "" {
			return n
		}
		return dev
	}
	return ""
}

// detectConvertedAddresses reports the addresses the container configures,
// without touching the archive. It is what feeds the collision warning.
func detectConvertedAddresses(path string) (NetReport, error) {
	f, err := os.Open(path)
	if err != nil {
		return NetReport{}, err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	nic := ""
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return NetReport{Unsupported: "no /etc/network/interfaces in the archive"}, nil
		}
		if err != nil {
			return NetReport{}, err
		}
		if hdr.Name == "backup/container/backup.yaml" {
			raw, _ := io.ReadAll(tr)
			nic = firstNICName(raw)
			continue
		}
		if hdr.Name == "backup/container/rootfs/etc/network/interfaces" {
			raw, _ := io.ReadAll(tr)
			_, addrs, _ := rewriteInterfaces(string(raw), nic, NetPlan{Mode: NetKeep})
			return NetReport{Interface: nic, Addresses: addrs}, nil
		}
	}
}

// rewriteConvertedInterfaces rewrites the single interfaces entry in the
// converted tar. It streams, so a multi-gigabyte rootfs is never held in RAM.
func rewriteConvertedInterfaces(path string, plan NetPlan) (NetReport, error) {
	src, err := os.Open(path)
	if err != nil {
		return NetReport{}, err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Dir(path), "vzdump-net-*.tar")
	if err != nil {
		return NetReport{}, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	tw := tar.NewWriter(tmp)
	tr := tar.NewReader(src)
	report := NetReport{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = tw.Close()
			tmp.Close()
			return NetReport{}, err
		}
		var data []byte
		if hdr.Typeflag == tar.TypeReg {
			data, _ = io.ReadAll(tr)
		}
		if hdr.Name == "backup/container/backup.yaml" {
			report.Interface = firstNICName(data)
		}
		if hdr.Name == "backup/container/rootfs/etc/network/interfaces" {
			out, addrs, changed := rewriteInterfaces(string(data), report.Interface, plan)
			report.Addresses = addrs
			report.Changed = changed
			data = []byte(out)
			hdr.Size = int64(len(data))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = tw.Close()
			tmp.Close()
			return NetReport{}, err
		}
		if len(data) > 0 {
			if _, err := tw.Write(data); err != nil {
				_ = tw.Close()
				tmp.Close()
				return NetReport{}, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		tmp.Close()
		return NetReport{}, err
	}
	if err := tmp.Close(); err != nil {
		return NetReport{}, err
	}
	if !report.Changed && report.Interface == "" {
		report.Unsupported = "no /etc/network/interfaces or NIC in the archive"
	}
	if err := os.Rename(tmpName, path); err != nil {
		return NetReport{}, err
	}
	return report, nil
}

// rewriteInterfaces applies the plan to one interface stanza. It returns the
// original addresses it found, so the caller can warn about a live conflict.
func rewriteInterfaces(content, ifname string, plan NetPlan) (string, []string, bool) {
	if ifname == "" {
		return content, nil, false
	}
	lines := strings.Split(content, "\n")
	start, end := -1, len(lines)
	for i, line := range lines {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) >= 4 && f[0] == "iface" && f[1] == ifname && f[2] == "inet" {
			start = i
			for j := i + 1; j < len(lines); j++ {
				ff := strings.Fields(strings.TrimSpace(lines[j]))
				if len(ff) > 0 && (ff[0] == "iface" || ff[0] == "auto" || ff[0] == "source" || ff[0] == "mapping" || ff[0] == "allow-hotplug") {
					end = j
					break
				}
			}
			break
		}
	}
	if start < 0 {
		if plan.Mode == NetKeep {
			return content, nil, false
		}
		block := "\nauto " + ifname + "\niface " + ifname + " inet dhcp\n"
		if plan.Mode == NetStatic {
			block = "\nauto " + ifname + "\niface " + ifname + " inet static\n\taddress " + plan.Address + "\n"
			if plan.Gateway != "" {
				block += "\tgateway " + plan.Gateway + "\n"
			}
		}
		return strings.TrimRight(content, "\n") + "\n" + block, nil, true
	}
	var addrs []string
	for _, line := range lines[start+1 : end] {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) >= 2 && f[0] == "address" {
			addrs = append(addrs, f[1])
		}
	}
	if plan.Mode == NetKeep {
		return content, addrs, false
	}
	changed := false
	out := make([]string, 0, len(lines)+2)
	for i := 0; i < start; i++ {
		out = append(out, lines[i])
	}
	method := "static"
	if plan.Mode == NetDHCP {
		method = "dhcp"
	}
	out = append(out, "iface "+ifname+" inet "+method)
	if plan.Mode == NetStatic {
		out = append(out, "\taddress "+plan.Address)
	}
	changed = true
	wroteGW := false
	for _, line := range lines[start+1 : end] {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) == 0 {
			out = append(out, line)
			continue
		}
		switch f[0] {
		case "address", "netmask", "broadcast":
			continue
		case "gateway":
			if plan.Mode == NetStatic && plan.Gateway != "" && !wroteGW {
				out = append(out, "\tgateway "+plan.Gateway)
				wroteGW = true
			}
			if plan.Mode == NetStatic && plan.Gateway == "" {
				out = append(out, line) // preserve the existing gateway
			}
			continue
		default:
			out = append(out, line)
		}
	}
	if plan.Mode == NetStatic && plan.Gateway != "" && !wroteGW {
		out = append(out, "\tgateway "+plan.Gateway)
	}
	out = append(out, lines[end:]...)
	return strings.Join(out, "\n"), addrs, changed
}

// ExportToProxmox converts a raw Incus backup stream (srcReader) into a
// Proxmox-compatible vzdump LXC tar.zst file written to w.
//
// The function:
//  1. Saves the Incus stream to a tempfile.
//  2. Extracts backup.yaml for container metadata.
//  3. Detects whether rootfs is squashfs blob or rootfs/ dir entries.
//     - squashfs: expands with unsquashfs (must be on PATH).
//     - dir: restores entries directly.
//  4. Writes final tar.zst with:
//     ./rootfs/...
//     ./etc/vzdump/pct.conf
//
// zstdLevel controls compression (1-22; 0 → 19).
func ExportToProxmox(srcReader io.Reader, w io.Writer, zstdLevel int) error {
	if zstdLevel < 1 || zstdLevel > 22 {
		zstdLevel = 19
	}

	// --- save to tmpfile ---
	tmp, err := os.CreateTemp("", "webkvm-incus-export-*.tar")
	if err != nil {
		return fmt.Errorf("vzdump: tmpfile: %w", err)
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	if _, err := io.Copy(tmp, srcReader); err != nil {
		return fmt.Errorf("vzdump: save stream: %w", err)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("vzdump: seek: %w", err)
	}

	// --- parse outer tar (may itself be compressed: Incus sometimes wraps) ---
	tmpPath := tmp.Name()
	tf, err := openMaybeCompressed(tmpPath)
	if err != nil {
		return fmt.Errorf("vzdump: open incus tar: %w", err)
	}
	defer tf.Close()

	type rootEntry struct {
		hdr  *tar.Header
		data []byte
	}

	var (
		meta       incusBackupMeta
		hasSquash  bool
		squashPath string // path to squashfs tmpfile (non-empty when hasSquash)
		rootItems  []rootEntry
	)

	srcTar := tar.NewReader(tf)
	for {
		hdr, err := srcTar.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("vzdump: iterate incus tar: %w", err)
		}

		name := filepath.ToSlash(hdr.Name)
		name = strings.TrimPrefix(name, "./")

		// Strip backup/container/ prefix (Incus default layout) and
		// backup/ prefix (flat layout) to normalize to rootfs/ paths.
		name = strings.TrimPrefix(name, "backup/container/")
		name = strings.TrimPrefix(name, "backup/")

		switch {
		case name == "backup.yaml":
			raw, _ := io.ReadAll(srcTar)
			_ = yaml.Unmarshal(raw, &meta)
			// Also try parsing as the newer Config format
			if meta.Container == nil {
				var cfg struct {
					Container *struct {
						Name    string                       `yaml:"name"`
						Config  map[string]string            `yaml:"config"`
						Arch    string                       `yaml:"architecture"`
						Devices map[string]map[string]string `yaml:"devices"`
					} `yaml:"container"`
				}
				if err := yaml.Unmarshal(raw, &cfg); err == nil && cfg.Container != nil {
					meta.Container = cfg.Container
				}
			}

		case name == "rootfs.squashfs":
			hasSquash = true
			// Stream squashfs to a tmpfile instead of loading into RAM
			// (containers can be multiple gigabytes).
			sqf, sqErr := os.CreateTemp("", "webkvm-sqsh-*.sfs")
			if sqErr != nil {
				return fmt.Errorf("vzdump: squash tmp: %w", sqErr)
			}
			squashPath = sqf.Name()
			if _, sqErr = io.Copy(sqf, srcTar); sqErr != nil {
				sqf.Close()
				os.Remove(squashPath)
				return fmt.Errorf("vzdump: write squash: %w", sqErr)
			}
			sqf.Close()

		case strings.HasPrefix(name, "rootfs/"):
			hdrCopy := *hdr
			hdrCopy.Name = name
			// Normalize hard link targets: strip backup/container/ prefix
			if hdrCopy.Linkname != "" && hdrCopy.Typeflag == tar.TypeLink {
				hdrCopy.Linkname = strings.TrimPrefix(hdrCopy.Linkname, "backup/container/")
			}
			var buf []byte
			if hdr.Typeflag == tar.TypeReg {
				buf, _ = io.ReadAll(srcTar)
			}
			rootItems = append(rootItems, rootEntry{hdr: &hdrCopy, data: buf})

		default:
			// skip index.yaml and other metadata
			_, _ = io.Copy(io.Discard, srcTar)
		}
	}

	// --- expand squashfs if needed ---
	var rootfsDir string
	if hasSquash && squashPath != "" {
		defer os.Remove(squashPath)

		rootfsDir, err = os.MkdirTemp("", "webkvm-rootfs-*")
		if err != nil {
			return fmt.Errorf("vzdump: rootfs tmpdir: %w", err)
		}
		defer os.RemoveAll(rootfsDir)

		cmd := exec.Command("unsquashfs", "-f", "-d", rootfsDir, squashPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("vzdump: unsquashfs failed: %w: %s", err, out)
		}
	}

	// --- build pct.conf from metadata ---
	pctConf := buildPctConf(meta)

	// --- write output tar.zst ---
	enc, err := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(zstdLevel)))
	if err != nil {
		return fmt.Errorf("vzdump: zstd writer: %w", err)
	}

	tw := tar.NewWriter(enc)

	// ./etc/vzdump/pct.conf
	if err := writeTarString(tw, "./etc/vzdump/pct.conf", pctConf); err != nil {
		return err
	}

	if rootfsDir != "" {
		// squashfs-expanded path: walk rootfsDir
		err = filepath.Walk(rootfsDir, func(path string, info os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, _ := filepath.Rel(rootfsDir, path)
			tarName := "./rootfs/" + filepath.ToSlash(rel)
			if rel == "." {
				tarName = "./rootfs"
			}

			hdr, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			hdr.Name = tarName

			// resolve symlink target for header
			if info.Mode()&os.ModeSymlink != 0 {
				link, _ := os.Readlink(path)
				hdr.Linkname = link
			}

			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			ff, err := os.Open(path)
			if err != nil {
				return err
			}
			_, err = io.Copy(tw, ff)
			ff.Close()
			return err
		})
		if err != nil {
			return fmt.Errorf("vzdump: walk rootfs: %w", err)
		}
	} else {
		// dir-entry path: emit rootItems already collected
		for _, e := range rootItems {
			hdr := *e.hdr
			// ensure ./rootfs/ prefix
			if !strings.HasPrefix(hdr.Name, "./") {
				hdr.Name = "./" + hdr.Name
			}
			if err := tw.WriteHeader(&hdr); err != nil {
				return fmt.Errorf("vzdump: write hdr %s: %w", hdr.Name, err)
			}
			if len(e.data) > 0 {
				if _, err := tw.Write(e.data); err != nil {
					return fmt.Errorf("vzdump: write data %s: %w", hdr.Name, err)
				}
			}
		}
	}

	if err := tw.Close(); err != nil {
		return fmt.Errorf("vzdump: close tar: %w", err)
	}
	return enc.Close()
}

// VzdumpFilename returns a Proxmox-compatible filename for a vzdump LXC
// backup, e.g. "vzdump-lxc-0-2026_09_21-15_04_05.tar.zst".
// vmid is the numeric Proxmox VMID; pass 0 if unknown.
func VzdumpFilename(name string, ts time.Time) string {
	stamp := ts.Format("2006_01_02-15_04_05")
	// Use the container name as a suffix since we don't have a Proxmox VMID.
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, name)
	return fmt.Sprintf("vzdump-lxc-%s-%s.tar.zst", safe, stamp)
}

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

// pctInfo holds the fields we extract from a vzdump pct.conf.
type pctInfo struct {
	name    string
	cores   string
	memory  string // in MB
	arch    string
	ostype  string
	nets    []pctNet
	priv    bool // unprivileged: 0
	nesting bool // features: nesting=1
	onboot  bool
}

// pctNet is one Proxmox netN entry. The importer used to drop these, which
// is why an imported container came up with no NIC at all.
type pctNet struct {
	name, bridge, hwaddr, ip, gw, ip6, gw6, mtu, vlan string
}

// parsePctConf parses Proxmox's pct.conf key: value format.
func parsePctConf(raw string) pctInfo {
	info := pctInfo{arch: "amd64", ostype: "unmanaged"}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "hostname":
			info.name = v
		case "cores":
			info.cores = v
		case "memory":
			info.memory = v
		case "arch":
			info.arch = v
		case "ostype":
			info.ostype = v
		case "unprivileged":
			info.priv = strings.TrimSpace(v) == "0"
		case "onboot":
			info.onboot = strings.TrimSpace(v) == "1"
		case "features":
			info.nesting = strings.Contains(strings.ReplaceAll(v, " ", ""), "nesting=1")
		default:
			if strings.HasPrefix(k, "net") && len(k) > 3 {
				if n, ok := parsePctNet(v); ok {
					info.nets = append(info.nets, n)
				}
			}
		}
	}
	return info
}

// parsePctNet reads "name=eth0,bridge=vmbr0,ip=192.168.1.3/24,gw=..." and
// keeps only what Incus can apply to a NIC device.
func parsePctNet(raw string) (pctNet, bool) {
	var n pctNet
	for _, part := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "name":
			n.name = v
		case "bridge":
			n.bridge = v
		case "hwaddr":
			n.hwaddr = v
		case "ip":
			n.ip = v
		case "gw":
			n.gw = v
		case "ip6":
			n.ip6 = v
		case "gw6":
			n.gw6 = v
		case "mtu":
			n.mtu = v
		case "tag":
			n.vlan = v
		}
	}
	if n.name == "" {
		return n, false
	}
	return n, true
}

// bridgeForWebKVM maps a Proxmox bridge onto the name WebKVM uses on its
// own host: vmbr0 -> br0, vmbr1 -> br1. An identically named bridge is kept.
func bridgeForWebKVM(bridge string) string {
	if strings.HasPrefix(bridge, "vmbr") {
		suffix := strings.TrimPrefix(bridge, "vmbr")
		if suffix != "" && reDigits.MatchString(suffix) {
			return "br" + suffix
		}
	}
	return bridge
}

// resolvePool normalizes the target pool name for the generated YAML.
// Incus itself uses "default" when nothing else is known, so that stays
// the fallback — but a caller that knows the real pool now gets to say
// so instead of having its choice overwritten by a constant.
func resolvePool(poolName string) string {
	if p := strings.TrimSpace(poolName); p != "" {
		return p
	}
	return "default"
}

var (
	reCT      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)
	reNetName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$`)
	reMAC     = regexp.MustCompile(`^([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}$`)
	reDigits  = regexp.MustCompile(`^[0-9]{1,7}$`)
	reWord    = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
	rePool    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
)

var knownArch = map[string]bool{
	"amd64": true, "x86_64": true, "i386": true, "i686": true, "arm64": true,
	"aarch64": true, "armhf": true, "armv7l": true, "riscv64": true, "ppc64el": true, "s390x": true,
}

// hasControl reports whether s contains control characters (newlines are the
// ones that would let a value break out of its YAML line).
func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// sanitize validates every pct.conf-derived value that reaches the generated
// backup.yaml, normalising the container name to a valid Incus hostname.
func (p *pctInfo) sanitize(poolName string) error {
	for _, v := range []string{p.name, p.cores, p.memory, p.arch, p.ostype, poolName} {
		if hasControl(v) {
			return fmt.Errorf("control characters are not allowed in the container configuration")
		}
	}
	p.name = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '-'
	}, p.name)
	p.name = strings.TrimLeft(p.name, "-")
	if !reCT.MatchString(p.name) {
		return fmt.Errorf("invalid container name %q", p.name)
	}
	if p.cores != "" && !reDigits.MatchString(p.cores) {
		return fmt.Errorf("invalid cores value %q", p.cores)
	}
	if p.memory != "" && !reDigits.MatchString(p.memory) {
		return fmt.Errorf("invalid memory value %q", p.memory)
	}
	if !knownArch[strings.ToLower(p.arch)] {
		return fmt.Errorf("unsupported architecture %q", p.arch)
	}
	if !reWord.MatchString(p.ostype) {
		return fmt.Errorf("invalid ostype %q", p.ostype)
	}
	if pn := strings.TrimSpace(poolName); pn != "" && !rePool.MatchString(pn) {
		return fmt.Errorf("invalid pool name %q", pn)
	}
	seen := map[string]bool{}
	for _, n := range p.nets {
		if seen[n.name] {
			return fmt.Errorf("duplicate network interface %q", n.name)
		}
		seen[n.name] = true
		for _, v := range []string{n.name, n.bridge, n.hwaddr, n.ip, n.gw, n.ip6, n.gw6, n.mtu, n.vlan} {
			if hasControl(v) {
				return fmt.Errorf("control characters are not allowed in the network configuration")
			}
		}
		if !reNetName.MatchString(n.name) {
			return fmt.Errorf("invalid network interface name %q", n.name)
		}
		if n.bridge != "" && !rePool.MatchString(n.bridge) {
			return fmt.Errorf("invalid bridge name %q", n.bridge)
		}
		if n.hwaddr != "" && !reMAC.MatchString(n.hwaddr) {
			return fmt.Errorf("invalid MAC address %q", n.hwaddr)
		}
		if n.mtu != "" && !reDigits.MatchString(n.mtu) {
			return fmt.Errorf("invalid MTU %q", n.mtu)
		}
		if n.vlan != "" && !reDigits.MatchString(n.vlan) {
			return fmt.Errorf("invalid VLAN id %q", n.vlan)
		}
		if err := validateNetIP(n.ip); err != nil {
			return err
		}
		if err := validateNetIP(n.ip6); err != nil {
			return err
		}
		if n.gw != "" && net.ParseIP(n.gw) == nil {
			return fmt.Errorf("invalid gateway %q", n.gw)
		}
		if n.gw6 != "" && net.ParseIP(n.gw6) == nil {
			return fmt.Errorf("invalid IPv6 gateway %q", n.gw6)
		}
	}
	return nil
}

// validateNetIP accepts the Proxmox spellings (dhcp, auto, manual, none) and
// a real CIDR address; anything else is rejected rather than passed to Incus.
func validateNetIP(v string) error {
	v = strings.TrimSpace(v)
	switch v {
	case "", "dhcp", "auto", "manual", "none":
		return nil
	}
	if _, _, err := net.ParseCIDR(v); err != nil {
		return fmt.Errorf("invalid network address %q", v)
	}
	return nil
}

type backupContainerYAML struct {
	Architecture    string                       `yaml:"architecture"`
	Config          map[string]string            `yaml:"config"`
	Devices         map[string]map[string]string `yaml:"devices"`
	Name            string                       `yaml:"name"`
	Profiles        []string                     `yaml:"profiles"`
	Stateful        bool                         `yaml:"stateful"`
	Description     string                       `yaml:"description"`
	Ephemeral       bool                         `yaml:"ephemeral"`
	ExpandedConfig  map[string]string            `yaml:"expanded_config"`
	ExpandedDevices map[string]map[string]string `yaml:"expanded_devices"`
	Status          string                       `yaml:"status"`
}

type backupVolumeYAML struct {
	Name        string            `yaml:"name"`
	Type        string            `yaml:"type"`
	ContentType string            `yaml:"content_type"`
	Config      map[string]string `yaml:"config"`
	Pool        string            `yaml:"pool"`
	Project     string            `yaml:"project"`
}

type backupYAMLDoc struct {
	Container backupContainerYAML `yaml:"container"`
	Volume    backupVolumeYAML    `yaml:"volume"`
}

// buildBackupYAML builds a minimal Incus backup.yaml from pctInfo. The
// document is produced by yaml.Marshal from typed fields (never by string
// concatenation), so no value can inject keys such as security.privileged
// or extra devices. Callers must run info.sanitize first.
func buildBackupYAML(info pctInfo, poolName string) string {
	pool := resolvePool(poolName)
	cpu := "1"
	if info.cores != "" {
		cpu = info.cores
	}
	mem := "512"
	if info.memory != "" {
		mem = info.memory
	}
	config := map[string]string{"limits.cpu": cpu, "limits.memory": mem + "MB"}
	if info.nesting {
		config["security.nesting"] = "true"
	}
	if info.priv {
		config["security.privileged"] = "true"
	}
	if info.onboot {
		config["boot.autostart"] = "true"
	}
	devices := map[string]map[string]string{
		"root": {"path": "/", "pool": pool, "type": "disk"},
	}
	for _, n := range info.nets {
		dev := map[string]string{"type": "nic", "nictype": "bridged", "name": n.name}
		if parent := bridgeForWebKVM(n.bridge); parent != "" {
			dev["parent"] = parent
		}
		if n.hwaddr != "" {
			dev["hwaddr"] = n.hwaddr
		}
		// Addresses are intentionally NOT copied onto the NIC: Incus refuses
		// ipv4.address on an unmanaged parent bridge, and a Proxmox container
		// already carries its addressing in /etc/network/interfaces. Proxmox
		// net0 values kept the NIC identity; the address lives inside the CT.
		if n.mtu != "" {
			dev["mtu"] = n.mtu
		}
		if n.vlan != "" {
			dev["vlan.id"] = n.vlan
		}
		devices[n.name] = dev
	}
	doc := backupYAMLDoc{
		Container: backupContainerYAML{
			Architecture:    info.arch,
			Config:          config,
			Devices:         devices,
			Name:            info.name,
			Profiles:        []string{"default"},
			Description:     "Imported from Proxmox vzdump",
			ExpandedConfig:  config,
			ExpandedDevices: devices,
			Status:          "Stopped",
		},
		Volume: backupVolumeYAML{
			Name: info.name, Type: "container", ContentType: "filesystem",
			Config: map[string]string{}, Pool: pool, Project: "default",
		},
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return ""
	}
	return string(out)
}

type indexYAMLDoc struct {
	Name    string `yaml:"name"`
	Backend string `yaml:"backend"`
	Pool    string `yaml:"pool"`
	Type    string `yaml:"type"`
}

// buildIndexYAML builds an Incus index.yaml with the flat top-level fields
// that backup.GetInfo() expects: name, backend, pool, type.
func buildIndexYAML(info pctInfo, poolName string) string {
	out, err := yaml.Marshal(indexYAMLDoc{Name: info.name, Backend: "dir", Pool: resolvePool(poolName), Type: "container"})
	if err != nil {
		return ""
	}
	return string(out)
}

// incusBackupMeta is the subset of Incus backup.yaml we need.
type incusBackupMeta struct {
	Container *struct {
		Name    string                       `yaml:"name"`
		Config  map[string]string            `yaml:"config"`
		Arch    string                       `yaml:"architecture"`
		Devices map[string]map[string]string `yaml:"devices"`
	} `yaml:"container"`
}

// bridgeForProxmox maps WebKVM's bridge names back to Proxmox's: br0 ->
// vmbr0. Unrelated names are kept so a deliberate shared bridge still works.
func bridgeForProxmox(bridge string) string {
	if strings.HasPrefix(bridge, "br") && !strings.HasPrefix(bridge, "br-") {
		if suffix := strings.TrimPrefix(bridge, "br"); suffix != "" && reDigits.MatchString(suffix) {
			return "vmbr" + suffix
		}
	}
	return bridge
}

// memoryMB converts an Incus limits.memory value ("512MiB", "2GiB",
// "1024MB", or bare bytes) into the whole MB pct.conf expects. Incus
// reports MiB/GiB, so trimming only "MB"/"GB" left "512MIB" behind and
// the importer rejected the archive it had just exported.
func memoryMB(v string) (int, bool) {
	s := strings.ToUpper(strings.TrimSpace(v))
	for _, u := range []struct {
		suffix string
		factor int
	}{
		{"TIB", 1 << 20}, {"TB", 1 << 20},
		{"GIB", 1 << 10}, {"GB", 1 << 10},
		{"MIB", 1}, {"MB", 1},
	} {
		if strings.HasSuffix(s, u.suffix) {
			n, err := strconv.Atoi(strings.TrimSuffix(s, u.suffix))
			if err != nil || n <= 0 {
				return 0, false
			}
			return n * u.factor, true
		}
	}
	n, err := strconv.Atoi(s) // bare bytes
	if err != nil || n < 1<<20 {
		return 0, false
	}
	return n / (1 << 20), true
}

// buildPctConf generates a minimal Proxmox pct.conf from Incus metadata.
func buildPctConf(meta incusBackupMeta) string {
	name := "webkvm-export"
	cores := "1"
	memory := "512"
	arch := "amd64"

	if meta.Container != nil {
		if meta.Container.Name != "" {
			name = meta.Container.Name
		}
		if meta.Container.Arch != "" {
			arch = meta.Container.Arch
		}
		cfg := meta.Container.Config
		if v := cfg["limits.cpu"]; v != "" {
			cores = v
		}
		if v := cfg["limits.memory"]; v != "" {
			if mb, ok := memoryMB(v); ok {
				memory = strconv.Itoa(mb)
			}
		}
	}

	base := fmt.Sprintf(`# Exported by WebKVM from Incus container %s
# %s
arch: %s
cores: %s
hostname: %s
memory: %s
ostype: unmanaged
rootfs: local:subvol-%s-disk-0,size=8G
`, name, time.Now().UTC().Format(time.RFC3339), arch, cores, name, memory, name)

	if meta.Container == nil {
		return base
	}
	cfg := meta.Container.Config
	// Without these the round trip loses the network device, the same gap
	// the import side had.
	var nets []string
	devNames := make([]string, 0, len(meta.Container.Devices))
	for dev := range meta.Container.Devices {
		devNames = append(devNames, dev)
	}
	sort.Strings(devNames)
	for _, dev := range devNames {
		d := meta.Container.Devices[dev]
		if d["type"] != "nic" {
			continue
		}
		ifname := d["name"]
		if ifname == "" {
			ifname = dev
		}
		parent := d["parent"]
		if parent == "" {
			parent = d["network"]
		}
		parts := []string{"name=" + ifname}
		if parent != "" {
			parts = append(parts, "bridge="+bridgeForProxmox(parent))
		}
		if mac := d["hwaddr"]; mac != "" {
			parts = append(parts, "hwaddr="+mac)
		}
		if ip := d["ipv4.address"]; ip != "" {
			parts = append(parts, "ip="+ip)
			if gw := d["ipv4.gateway"]; gw != "" {
				parts = append(parts, "gw="+gw)
			}
		}
		parts = append(parts, "type=veth")
		nets = append(nets, fmt.Sprintf("net%d: %s", len(nets), strings.Join(parts, ",")))
	}
	if len(nets) > 0 {
		base += strings.Join(nets, "\n") + "\n"
	}
	// Proxmox defaults to privileged; Incus defaults to unprivileged.
	if cfg["security.privileged"] == "true" {
		base += "unprivileged: 0\n"
	} else {
		base += "unprivileged: 1\n"
	}
	if cfg["security.nesting"] == "true" {
		base += "features: nesting=1\n"
	}
	if cfg["boot.autostart"] == "true" {
		base += "onboot: 1\n"
	}
	return base
}

// writeTarString adds a single regular file entry to tw.
func writeTarString(tw *tar.Writer, name, content string) error {
	hdr := &tar.Header{
		Name:     name,
		Mode:     0644,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
		ModTime:  time.Now().UTC(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("vzdump: write header %s: %w", name, err)
	}
	if _, err := io.WriteString(tw, content); err != nil {
		return fmt.Errorf("vzdump: write body %s: %w", name, err)
	}
	return nil
}

// openMaybeCompressed opens a (possibly gzip or zstd compressed) file and
// returns a ReadCloser of the raw (decompressed) stream.
type multiCloser struct {
	io.Reader
	closers []io.Closer
}

func (m *multiCloser) Close() error {
	var last error
	for i := len(m.closers) - 1; i >= 0; i-- {
		if err := m.closers[i].Close(); err != nil {
			last = err
		}
	}
	return last
}

func openMaybeCompressed(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	br := bufio.NewReaderSize(f, 4096)
	head, _ := br.Peek(4)

	mc := &multiCloser{closers: []io.Closer{f}}

	if len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b {
		gz, err := newGzipReader(br)
		if err != nil {
			f.Close()
			return nil, err
		}
		mc.closers = append(mc.closers, gz)
		mc.Reader = gz
		return mc, nil
	}
	if len(head) >= 4 && head[0] == 0x28 && head[1] == 0xb5 && head[2] == 0x2f && head[3] == 0xfd {
		dec, err := zstd.NewReader(br)
		if err != nil {
			f.Close()
			return nil, err
		}
		mc.closers = append(mc.closers, zstdCloser{dec})
		mc.Reader = dec
		return mc, nil
	}

	mc.Reader = br
	return mc, nil
}

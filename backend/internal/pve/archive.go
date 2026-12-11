package pve

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// writeArchive produces the same shape the native export produces, so the
// import goes through the existing hardened path:
//
//	domain.xml
//	disks/<basename>   (one per guest disk)
//	manifest.txt
func writeArchive(ctx context.Context, path, domainXML string, disks []localDisk) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()

	zw, err := zstd.NewWriter(f, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return err
	}
	tw := tar.NewWriter(zw)

	if err := writeEntry(tw, "domain.xml", []byte(domainXML), 0o600); err != nil {
		return err
	}
	manifest := "name=" + filepath.Base(path) + "\n"
	for i, d := range disks {
		if err := ctx.Err(); err != nil {
			return err
		}
		arc := "disks/" + filepath.Base(d.Path)
		if err := writeFileEntry(tw, arc, d.Path); err != nil {
			return err
		}
		manifest += fmt.Sprintf("disk%d=%s\n", i, filepath.Base(d.Path))
	}
	if err := writeEntry(tw, "manifest.txt", []byte(manifest), 0o600); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return f.Close()
}

func writeEntry(tw *tar.Writer, name string, body []byte, mode int64) error {
	hdr := &tar.Header{Name: name, Mode: mode, Size: int64(len(body)), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(body)
	return err
}

func writeFileEntry(tw *tar.Writer, name, src string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	hdr := &tar.Header{Name: name, Mode: 0o600, Size: fi.Size(), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

// localDisk is one disk file already on this host, ready to be archived.
type localDisk struct {
	Path string
	Key  string
}

// parseConfFile parses the qm-server config extracted from the backup. The
// format is one "key: value" per line, the same as `qm config`.
func parseConfFile(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}

// configKeyFromDevname maps a vma device name to its configuration key:
// drive-scsi0 -> scsi0, drive-tpmstate0-backup -> tpmstate0. It is the
// fallback for archives without a #qmdump#map line.
func configKeyFromDevname(dev string) string {
	dev = strings.TrimSuffix(strings.TrimSpace(dev), ".raw")
	dev = strings.TrimPrefix(dev, "disk-")
	dev = strings.TrimPrefix(dev, "drive-")
	dev = strings.TrimSuffix(dev, "-backup")
	return dev
}

// devnameFromFile turns the extracted file name back into the vma device
// name: disk-drive-scsi0.raw -> drive-scsi0.
func devnameFromFile(base string) string {
	b := strings.TrimSuffix(strings.TrimSpace(base), ".raw")
	return strings.TrimPrefix(b, "disk-")
}

// parseQmdumpMap reads the exact device-to-config mapping Proxmox writes into
// the extracted configuration:
//
//	#qmdump#map:scsi0:drive-scsi0:nvme0:raw:
//
// The key is the config key (scsi0), the value the vma device name
// (drive-scsi0).
func parseQmdumpMap(path string) map[string]string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#qmdump#map:") {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(line, "#qmdump#map:"), ":")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			out[parts[1]] = parts[0]
		}
	}
	return out
}

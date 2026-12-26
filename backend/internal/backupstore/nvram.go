package backupstore

import (
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
)

// NVRAMEntry is the file of an archive with the UEFI variables of the VM.
// Versions before 0.1.24 skip it.
const NVRAMEntry = "nvram.fd"

// MaxNVRAMBytes is more than any firmware uses.
const MaxNVRAMBytes = 8 << 20

var (
	nvramRe       = regexp.MustCompile(`(?s)<nvram\b(?:[^>]*/>|[^>]*>(.*?)</nvram>)`)
	nvramSourceRe = regexp.MustCompile(`<source\b[^>]*\bfile=['"]([^'"]+)['"]`)
)

// NVRAMPath is the file with the UEFI variables of a VM, or nothing.
func NVRAMPath(domainXML string) string {
	for _, m := range nvramRe.FindAllStringSubmatch(domainXML, -1) {
		path := strings.TrimSpace(m[1])
		if s := nvramSourceRe.FindStringSubmatch(path); s != nil {
			path = s[1]
		}
		if strings.HasPrefix(path, "/") {
			return html.UnescapeString(path)
		}
	}
	return ""
}

// ReadNVRAM reads the UEFI variables of a VM. A VM that never started, or that
// has no UEFI, has none.
func ReadNVRAM(domainXML string) ([]byte, error) {
	path := NVRAMPath(domainXML)
	if path == "" {
		return nil, nil
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > MaxNVRAMBytes {
		return nil, fmt.Errorf("%s is not a file of UEFI variables", path)
	}
	f, err := os.Open(path) // lgtm[go/path-injection] - the path is the one libvirt has for the VM
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, MaxNVRAMBytes))
}

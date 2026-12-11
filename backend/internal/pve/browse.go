package pve

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxBrowsePathLen = 4096
	maxBrowseEntries = 500
)

// BrowseEntry represents one subdirectory on the remote Proxmox node.
type BrowseEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// BrowseResult is the directory listing and optional mountpoint free space
// returned by SSHRunner.Browse.
type BrowseResult struct {
	Path      string        `json:"path"`
	Parent    string        `json:"parent"`
	Entries   []BrowseEntry `json:"entries"`
	FreeBytes *int64        `json:"free_bytes,omitempty"`
}

// ErrInvalidBrowsePath indicates the caller supplied a disallowed or malformed path.
var ErrInvalidBrowsePath = errors.New("invalid browse path")

// SuggestedBrowseRoots returns the starting directories offered when the
// browser opens at "" or "/".
func SuggestedBrowseRoots() []BrowseEntry {
	roots := []string{"/var/tmp", "/tmp", "/mnt", "/root", "/"}
	out := make([]BrowseEntry, 0, len(roots))
	for _, r := range roots {
		out = append(out, BrowseEntry{Name: r, Path: r})
	}
	return out
}

// ValidateBrowsePath checks that raw is safe to pass (shell-quoted) to ls/df
// on the Proxmox node. Empty or "/" selects the suggested roots list.
func ValidateBrowsePath(raw string) (clean string, isRoot bool, err error) {
	if raw == "" || raw == "/" {
		return raw, true, nil
	}
	if len(raw) > maxBrowsePathLen {
		return "", false, fmt.Errorf("%w: path exceeds %d bytes", ErrInvalidBrowsePath, maxBrowsePathLen)
	}
	if !utf8.ValidString(raw) {
		return "", false, fmt.Errorf("%w: path must be valid UTF-8", ErrInvalidBrowsePath)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", false, fmt.Errorf("%w: path contains control characters", ErrInvalidBrowsePath)
		}
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return "", false, fmt.Errorf("%w: path must not contain '..'", ErrInvalidBrowsePath)
		}
	}
	if !filepath.IsAbs(raw) {
		return "", false, fmt.Errorf("%w: path must be absolute", ErrInvalidBrowsePath)
	}
	clean = filepath.Clean(raw)
	if clean == "/" {
		return "/", true, nil
	}
	for _, denied := range []string{"/proc", "/sys", "/dev"} {
		if clean == denied || strings.HasPrefix(clean, denied+"/") {
			return "", false, fmt.Errorf("%w: %s is denied", ErrInvalidBrowsePath, denied)
		}
	}
	return clean, false, nil
}

// ValidateExportDir validates a non-empty remote target directory path.
func ValidateExportDir(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("%w: dir is required", ErrInvalidBrowsePath)
	}
	clean, isRoot, err := ValidateBrowsePath(raw)
	if err != nil {
		return "", err
	}
	if isRoot {
		return "/", nil
	}
	return clean, nil
}

// ParseLSOutput extracts sorted directory entries (lines ending in '/') from
// `LC_ALL=C ls -1Ap -- <dir>` output, capped at 500 entries.
func ParseLSOutput(out, dir string) []BrowseEntry {
	entries := []BrowseEntry{}
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" || !strings.HasSuffix(line, "/") {
			continue
		}
		name := strings.TrimSuffix(line, "/")
		if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
			continue
		}
		if hasControlChars(name) || seen[name] {
			continue
		}
		seen[name] = true
		entries = append(entries, BrowseEntry{
			Name: name,
			Path: path.Join(dir, name),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name < entries[j].Name
	})
	if len(entries) > maxBrowseEntries {
		entries = entries[:maxBrowseEntries]
	}
	return entries
}

// ParseDFOutput extracts available free bytes from `df -Pk -- <path>`.
func ParseDFOutput(out string) (int64, bool) {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) < 2 {
		return 0, false
	}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		if _, err := strconv.ParseInt(fields[1], 10, 64); err != nil && fields[1] != "-" {
			continue
		}
		availKB, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil || availKB < 0 || availKB > math.MaxInt64/1024 {
			continue
		}
		return availKB * 1024, true
	}
	return 0, false
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// Browse lists subdirectories of rawPath on the remote Proxmox node over SSH.
func (r *SSHRunner) Browse(ctx context.Context, rawPath string) (BrowseResult, error) {
	clean, isRoot, err := ValidateBrowsePath(rawPath)
	if err != nil {
		return BrowseResult{}, err
	}
	if isRoot {
		return BrowseResult{
			Path:    clean,
			Parent:  "",
			Entries: SuggestedBrowseRoots(),
		}, nil
	}
	client, cleanup, err := r.dial(ctx)
	if err != nil {
		return BrowseResult{}, err
	}
	defer cleanup()

	q := shellQuote(clean)
	lsOut, err := r.runExecOn(ctx, client, "LC_ALL=C ls -1Ap -- "+q)
	if err != nil {
		return BrowseResult{}, err
	}
	entries := ParseLSOutput(lsOut, clean)
	res := BrowseResult{
		Path:    clean,
		Parent:  path.Dir(clean),
		Entries: entries,
	}
	if dfOut, dfErr := r.runExecOn(ctx, client, "LC_ALL=C df -Pk -- "+q); dfErr == nil {
		if freeBytes, ok := ParseDFOutput(dfOut); ok {
			res.FreeBytes = &freeBytes
		}
	}
	return res, nil
}

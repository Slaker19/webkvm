package compute

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

const maxUsernsID = 4294967294 // UINT32_MAX - 1 (0xffffffff is Linux INVALID_UID/GID)

// ValidateRawIDMap validates Incus raw.idmap syntax: one or more lines of
// "both|uid|gid <host> <container>" where <host> and <container> are single IDs
// or inclusive ranges "<start>-<end>" of equal length. Blank lines are ignored
// and the canonical newline-joined string is returned.
func ValidateRawIDMap(raw string) (string, error) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.TrimSpace(normalized) == "" {
		return "", nil
	}

	rawLines := strings.Split(normalized, "\n")
	out := make([]string, 0, len(rawLines))
	for i, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) != 3 {
			return "", fmt.Errorf("%w: invalid raw.idmap line %d (%q): expected \"both|uid|gid <host> <container>\"", ErrInvalidInput, i+1, trimmed)
		}
		kind, hostSpec, containerSpec := fields[0], fields[1], fields[2]
		switch kind {
		case "both", "uid", "gid":
		default:
			return "", fmt.Errorf("%w: invalid raw.idmap type %q on line %d (expected both, uid, or gid)", ErrInvalidInput, kind, i+1)
		}
		hostSize, err := parseIDMapRange(hostSpec)
		if err != nil {
			return "", fmt.Errorf("%w: invalid host ID/range %q on line %d: %v", ErrInvalidInput, hostSpec, i+1, err)
		}
		containerSize, err := parseIDMapRange(containerSpec)
		if err != nil {
			return "", fmt.Errorf("%w: invalid container ID/range %q on line %d: %v", ErrInvalidInput, containerSpec, i+1, err)
		}
		if hostSize != containerSize {
			return "", fmt.Errorf("%w: raw.idmap line %d host range size (%d) does not match container range size (%d)", ErrInvalidInput, i+1, hostSize, containerSize)
		}
		out = append(out, kind+" "+hostSpec+" "+containerSpec)
	}
	return strings.Join(out, "\n"), nil
}

func parseIDMapRange(spec string) (int64, error) {
	if strings.HasPrefix(spec, "-") {
		return 0, fmt.Errorf("ID %q must be a non-negative integer", spec)
	}
	parts := strings.Split(spec, "-")
	if len(parts) > 2 {
		return 0, fmt.Errorf("invalid range syntax")
	}
	start, err := parseUsernsID(parts[0])
	if err != nil {
		return 0, err
	}
	if len(parts) == 1 {
		return 1, nil
	}
	end, err := parseUsernsID(parts[1])
	if err != nil {
		return 0, err
	}
	if end < start {
		return 0, fmt.Errorf("range end (%d) must be >= start (%d)", end, start)
	}
	return end - start + 1, nil
}

func parseUsernsID(s string) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("empty ID")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("ID %q must be a non-negative integer", s)
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 || v > maxUsernsID {
		return 0, fmt.Errorf("ID %q out of valid range (0-%d)", s, maxUsernsID)
	}
	return v, nil
}

// ValidateContainerMountPath ensures an optional container disk mount path is
// a clean absolute path inside the container and not "/".
func ValidateContainerMountPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if strings.Contains(p, "..") || strings.ContainsAny(p, "\n\r\t\x00") {
		return "", fmt.Errorf("%w: invalid container mount path %q", ErrInvalidInput, p)
	}
	clean := filepath.Clean(p)
	if !filepath.IsAbs(clean) || clean == "/" {
		return "", fmt.Errorf("%w: container mount path %q must be an absolute path other than /", ErrInvalidInput, p)
	}
	return clean, nil
}

package ha

import (
	"bufio"
	"os"
	"strings"
)

// pcsPackageVersion reads the installed pcs version from a dpkg status file
// (default /var/lib/dpkg/status). It reads a file rather than running a
// command, so the plan does not change the command sequence the setup tests
// assert. found is false when pcs is not listed.
func pcsPackageVersion(statusPath string) (version string, found bool, err error) {
	f, err := os.Open(statusPath)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	isPCS := false
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			isPCS = false
		case strings.HasPrefix(line, "Package: "):
			isPCS = strings.TrimPrefix(line, "Package: ") == "pcs"
		case isPCS && strings.HasPrefix(line, "Version: "):
			return strings.TrimPrefix(line, "Version: "), true, nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", false, err
	}
	return "", false, nil
}

// upstreamVersion strips a Debian revision (0.12.0.2-1 -> 0.12.0.2).
func upstreamVersion(v string) string {
	up, _, _ := strings.Cut(v, "-")
	return up
}

package ha

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const dpkgStatusFixture = `Package: libc6
Status: install ok installed
Version: 2.41-12+deb13u5

Package: pcs
Status: install ok installed
Version: 0.12.0.2-1
Depends: python3

Package: corosync
Status: install ok installed
Version: 3.1.9-2+deb13u1
`

func writeDpkg(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "status")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPCSPackageVersionFromDpkgStatus(t *testing.T) {
	v, found, err := pcsPackageVersion(writeDpkg(t, dpkgStatusFixture))
	if err != nil || !found || v != "0.12.0.2-1" {
		t.Fatalf("want pcs 0.12.0.2-1, got v=%q found=%v err=%v", v, found, err)
	}
}

func TestPCSPackageVersionAbsent(t *testing.T) {
	_, found, err := pcsPackageVersion(writeDpkg(t, "Package: libc6\nVersion: 1\n"))
	if err != nil || found {
		t.Fatalf("pcs absent must be found=false, err=nil: found=%v err=%v", found, err)
	}
}

func TestPCSPackageVersionMissingFile(t *testing.T) {
	if _, _, err := pcsPackageVersion(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("missing status file must be an error")
	}
}

func TestValidatedPCSVersionIgnoresDebianRevision(t *testing.T) {
	if !validatedPCSVersion("0.12.0.2-1") {
		t.Fatal("0.12.0.2-1 must be validated (upstream 0.12.0.2)")
	}
	if validatedPCSVersion("0.12.2-1") {
		t.Fatal("0.12.2-1 must not be validated")
	}
	if got := upstreamVersion("0.12.1-3+b1"); got != "0.12.1" {
		t.Fatalf("upstreamVersion: got %q", got)
	}
}

func TestSelfResolutionDetailHasNoDuplicates(t *testing.T) {
	env := selfEnv("n1", []string{"127.0.1.1", "127.0.1.1"}, nil)
	ok, detail := selfResolutionCheck(t.Context(), env)
	if ok {
		t.Fatal("loopback only must fail")
	}
	if strings.Count(detail, "127.0.1.1") != 1 {
		t.Fatalf("address listed twice: %q", detail)
	}
}

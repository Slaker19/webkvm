package pve

import (
	"archive/tar"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"webkvm/internal/libvirt"
	"webkvm/internal/vzdump"
)

// TestE2EAgainstRealProxmox is the only test that talks to a real node. It is
// skipped unless PVE_E2E=1, so CI and ordinary runs never touch a hypervisor.
//
// Required environment:
//
//	PVE_E2E=1
//	PVE_HOST            host or IP (default 127.0.0.1)
//	PVE_TOKEN_ID        user@realm!tokenname
//	PVE_TOKEN_SECRET    token secret
//	PVE_SSH_KEY         private key path
//	PVE_SSH_KNOWN_HOSTS known_hosts path
//	PVE_CT_VMID         container vmid to migrate
//	PVE_VM_VMID         QEMU vmid to migrate
func TestE2EAgainstRealProxmox(t *testing.T) {
	if os.Getenv("PVE_E2E") != "1" {
		t.Skip("set PVE_E2E=1 to run against a real Proxmox node")
	}
	host := envOr("PVE_HOST", "127.0.0.1")
	api, err := NewAPIClient(host, 8006, os.Getenv("PVE_TOKEN_ID"), os.Getenv("PVE_TOKEN_SECRET"), true)
	if err != nil {
		t.Fatal(err)
	}
	ssh := &SSHRunner{
		User:           "root",
		Host:           host,
		Port:           22,
		KeyPath:        os.Getenv("PVE_SSH_KEY"),
		KnownHostsPath: os.Getenv("PVE_SSH_KNOWN_HOSTS"),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	t.Run("inventory", func(t *testing.T) {
		guests, err := api.ListGuests(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(guests) == 0 {
			t.Fatal("the token sees no guests")
		}
		for _, g := range guests {
			if g.Name == "" || g.Node == "" || (g.Type != TypeQEMU && g.Type != TypeLXC) {
				t.Errorf("incomplete guest row: %+v", g)
			}
		}
	})

	t.Run("container", func(t *testing.T) {
		vmid := atoiOr(t, os.Getenv("PVE_CT_VMID"))
		if vmid == 0 {
			t.Skip("PVE_CT_VMID not set")
		}
		dir := t.TempDir()
		res, err := Import(ctx, Options{
			API: api, SSH: ssh, Node: nodeOf(t, api, ctx, vmid), VMID: vmid, Type: TypeLXC,
			Mode: "stop", LocalDir: dir, Progress: func(pct int, stage string) {
				t.Logf("%3d%% %s", pct, stage)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(res.ArchivePath)
		if err != nil || fi.Size() == 0 {
			t.Fatalf("archive missing or empty: %v", err)
		}
		ok, err := vzdump.IsVzdumpLXC(res.ArchivePath)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Errorf("%s is not recognised as a Proxmox LXC vzdump archive", res.ArchivePath)
		}
		t.Logf("container archive: %s (%d bytes)", res.ArchivePath, fi.Size())
	})

	t.Run("qemu", func(t *testing.T) {
		vmid := atoiOr(t, os.Getenv("PVE_VM_VMID"))
		if vmid == 0 {
			t.Skip("PVE_VM_VMID not set")
		}
		dir := t.TempDir()
		res, err := Import(ctx, Options{
			API: api, SSH: ssh, Node: nodeOf(t, api, ctx, vmid), VMID: vmid, Type: TypeQEMU,
			Mode: "stop", LocalDir: dir, Network: "br0",
			Progress: func(pct int, stage string) {
				t.Logf("%3d%% %s", pct, stage)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		xmlStr, disks := readArchive(t, res.ArchivePath)
		if len(disks) == 0 {
			t.Fatal("archive has no disks")
		}
		allowed := map[string]bool{}
		for _, d := range disks {
			allowed["/pool/"+d] = true
		}
		// The importer rewrites the paths, so validate with the archive's own
		// paths rewritten to what the importer would extract.
		sanitised, err := libvirt.SanitizeDomainXML(rewriteDiskPaths(xmlStr, disks),
			libvirt.DomainPolicy{AllowedDiskFiles: allowed})
		if err != nil {
			t.Fatalf("the importer would refuse this archive's domain.xml: %v\n%s", err, xmlStr)
		}
		if !strings.Contains(sanitised, "<name>"+res.Name+"</name>") {
			t.Errorf("name %q missing from the sanitised XML:\n%s", res.Name, sanitised)
		}
		t.Logf("qemu archive: %s, %d disk(s), warnings: %v", res.ArchivePath, len(disks), res.Warnings)
	})
}

func readArchive(t *testing.T, path string) (string, []string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	var xmlStr string
	var disks []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case hdr.Name == "domain.xml":
			b, _ := io.ReadAll(io.LimitReader(tr, 1<<20))
			xmlStr = string(b)
		case strings.HasPrefix(hdr.Name, "disks/"):
			disks = append(disks, filepath.Base(hdr.Name))
			if _, err := io.Copy(io.Discard, tr); err != nil {
				t.Fatal(err)
			}
		}
	}
	return xmlStr, disks
}

// rewriteDiskPaths points every <source file> at the path the importer would
// extract to. The importer matches by basename, so the test must too.
func rewriteDiskPaths(xmlStr string, disks []string) string {
	re := regexp.MustCompile(`<source file='([^']+)'/>`)
	return re.ReplaceAllStringFunc(xmlStr, func(m string) string {
		sub := re.FindStringSubmatch(m)
		if len(sub) < 2 {
			return m
		}
		base := filepath.Base(sub[1])
		for _, d := range disks {
			if d == base {
				return "<source file='/pool/" + base + "'/>"
			}
		}
		return m
	})
}

func nodeOf(t *testing.T, api *APIClient, ctx context.Context, vmid int) string {
	t.Helper()
	guests, err := api.ListGuests(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range guests {
		if g.VMID == vmid {
			return g.Node
		}
	}
	t.Fatalf("guest %d not found", vmid)
	return ""
}

func atoiOr(t *testing.T, s string) int {
	t.Helper()
	if strings.TrimSpace(s) == "" {
		return 0
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			t.Fatalf("not a number: %q", s)
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

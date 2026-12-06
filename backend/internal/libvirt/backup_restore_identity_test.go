package libvirt

import (
	"archive/tar"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	lv "libvirt.org/go/libvirt"
)

func TestBackupRestoreClearsOriginalDomainIdentity(t *testing.T) {
	const domain = `<domain type="kvm">
  <name>source</name>
  <uuid>c539189f-e150-4242-a3c8-1d3eb5787402</uuid>
  <os><nvram template="/template.fd">/source_VARS.fd</nvram></os>
  <devices>
    <interface type="network"><mac address="52:54:00:11:22:33" type="static"/><source network="default"/></interface>
    <interface type="bridge"><mac address='52:54:00:11:22:34'></mac><source bridge="br0"/></interface>
  </devices>
</domain>`
	got := clearImportedDomainIdentity(domain)
	for _, original := range []string{"<uuid>", "<mac ", "/source_VARS.fd"} {
		if strings.Contains(got, original) {
			t.Errorf("import XML retains %q: %s", original, got)
		}
	}
	for _, keep := range []string{`<nvram template="/template.fd"/>`, `network="default"`, `bridge="br0"`} {
		if !strings.Contains(got, keep) {
			t.Errorf("import XML lost %q: %s", keep, got)
		}
	}
}

func TestImportDomainDiscardsOriginalMAC(t *testing.T) {
	const originalMAC = "52:54:00:11:22:33"
	const domain = `<domain type="kvm">
  <name>source</name>
  <memory unit="KiB">8192</memory>
  <vcpu>1</vcpu>
  <os><type>hvm</type></os>
  <devices>
    <interface type="network"><mac address="` + originalMAC + `"/><source network="default"/></interface>
  </devices>
</domain>`

	for _, tc := range []struct {
		label, newName, wantName string
	}{
		{label: "explicit name", newName: "restored", wantName: "restored"},
		{label: "archive name", wantName: "source"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			conn, err := lv.NewConnect("test:///default")
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			c := &Connector{conn: conn, uri: "test:///default"}
			dir := t.TempDir()
			pool, err := conn.StoragePoolCreateXML(fmt.Sprintf(
				`<pool type="dir"><name>restore-test</name><target><path>%s</path></target></pool>`, xmlEscape(dir)), 0)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Free()

			var archive bytes.Buffer
			writer := tar.NewWriter(&archive)
			if err := writer.WriteHeader(&tar.Header{Name: "domain.xml", Mode: 0600, Size: int64(len(domain))}); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Write([]byte(domain)); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "backup.tar")
			if err := os.WriteFile(path, archive.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}

			id, name, _, err := c.ImportDomain(path, tc.newName, "restore-test", ImportOpts{})
			if err != nil {
				t.Fatal(err)
			}
			if name != tc.wantName {
				t.Fatalf("imported name = %q, want %q", name, tc.wantName)
			}
			imported, err := conn.LookupDomainByUUIDString(id)
			if err != nil {
				t.Fatal(err)
			}
			defer imported.Free()
			xml, err := imported.GetXMLDesc(lv.DOMAIN_XML_INACTIVE)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(xml, originalMAC) || !strings.Contains(xml, "<interface ") {
				t.Fatalf("expected the imported NIC without its original MAC: %s", xml)
			}
		})
	}
}

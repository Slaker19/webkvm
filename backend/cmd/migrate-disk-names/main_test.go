package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"libvirt.org/go/libvirt"
)

func TestMigratePoolPreservesBothDiskRenames(t *testing.T) {
	pool := t.TempDir()
	const vm = "migration-test"
	oldPaths := []string{filepath.Join(pool, "legacy-one.qcow2"), filepath.Join(pool, "legacy-two.qcow2")}
	for i, path := range oldPaths {
		if err := os.WriteFile(path, []byte{byte(i)}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := libvirt.NewConnect("test:///default")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	dom, err := conn.DomainDefineXML(fmt.Sprintf(`<domain type="test">
		<name>%s</name><memory>8192</memory><vcpu>1</vcpu><os><type>hvm</type></os>
		<devices>
			<disk type="file" device="disk"><source file="%s"/><target dev="vda" bus="virtio"/></disk>
			<disk type="file" device="disk"><source file="%s"/><target dev="vdb" bus="virtio"/></disk>
		</devices>
	</domain>`, vm, oldPaths[0], oldPaths[1]))
	if err != nil {
		t.Fatal(err)
	}
	defer dom.Free()
	desc, err := dom.GetXMLDesc(0)
	if err != nil {
		t.Fatal(err)
	}
	refs := map[string][]string{}
	for _, src := range extractSourceFiles(desc) {
		refs[filepath.Base(src)] = []string{vm}
	}
	stats := struct{ renamed, skipped, orphans, errors int }{}
	if err := migratePool(pool, refs, map[string]string{vm: desc}, conn, false, false, &stats); err != nil {
		t.Fatal(err)
	}
	if stats.renamed != 2 || stats.errors != 0 {
		t.Fatalf("unexpected migration summary: %+v", stats)
	}
	desc, err = dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		t.Fatal(err)
	}
	got := extractSourceFiles(desc)
	want := []string{filepath.Join(pool, vm+".qcow2"), filepath.Join(pool, vm+"-2.qcow2")}
	if !slices.Equal(got, want) {
		t.Fatalf("disk sources: got %v, want %v", got, want)
	}
	for i, path := range want {
		if b, err := os.ReadFile(path); err != nil || len(b) != 1 || b[0] != byte(i) {
			t.Fatalf("wrong disk content at %q: %v, %v", path, b, err)
		}
	}
}

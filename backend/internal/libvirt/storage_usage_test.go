package libvirt

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"webkvm/internal/models"
)

func TestDomainDiskSourcesIncludePoolVolumesAndBackingFiles(t *testing.T) {
	sources := newDomainDiskSources(true)
	err := sources.addXML(`<domain><devices>
		<disk type="file"><source file="/srv/disks/leaf.qcow2"/>
			<backingStore><source file="/srv/disks/base.qcow2"/></backingStore>
		</disk>
		<disk type="volume"><source pool="default-pool" volume="in-use.qcow2"/></disk>
	</devices></domain>`)
	if err != nil {
		t.Fatal(err)
	}
	for _, vol := range []models.StorageVolume{
		{Path: "/srv/disks/leaf.qcow2"},
		{Path: "/srv/disks/base.qcow2"},
		{Pool: "default-pool", Name: "in-use.qcow2"},
	} {
		if !sources.contains(vol) {
			t.Errorf("missing use for %+v", vol)
		}
	}
	if sources.contains(models.StorageVolume{Pool: "other-pool", Name: "in-use.qcow2", Path: "/other/in-use.qcow2"}) {
		t.Fatal("a volume with the same name in another pool is available")
	}
}

func TestCreateDomainRejectsExistingVolumeInUse(t *testing.T) {
	c := NewConnector(testConnURI, nil)
	if err := c.Open(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	const pool, disk = "default-pool", "already-in-use.qcow2"
	volume, err := c.CreateStorageVolume(models.CreateVolumeRequest{
		Name: disk, Pool: pool, Format: "qcow2", Capacity: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	dom, err := c.conn.DomainDefineXML(fmt.Sprintf(`<domain type="test">
		<name>disk-owner</name><memory>8192</memory><vcpu>1</vcpu><os><type>hvm</type></os>
		<devices><disk type="file" device="disk"><source file="%s"/><target dev="vda" bus="virtio"/></disk></devices>
	</domain>`, volume.Path))
	if err != nil {
		t.Fatal(err)
	}
	defer dom.Free()
	volumes, err := c.ListStorageVolumes(pool)
	if err != nil {
		t.Fatal(err)
	}
	inUse := false
	for _, v := range volumes {
		if v.Name == disk {
			inUse = v.InUse
		}
	}
	if !inUse {
		t.Fatalf("%s was not marked in use: %+v", disk, volumes)
	}
	_, err = c.CreateDomain(models.CreateVMRequest{
		Name: "second-vm", StoragePool: pool, ExistingDiskPool: pool, ExistingDiskName: disk,
	})
	if !errors.Is(err, ErrExistingDiskInUse) {
		t.Fatalf("error = %v, want ErrExistingDiskInUse", err)
	}
}

func TestStoragePathInUseWithoutVolume(t *testing.T) {
	c := NewConnector(testConnURI, nil)
	if err := c.Open(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.qcow2")
	alias := filepath.Join(dir, "alias.qcow2")
	if err := os.Symlink(missing, alias); err != nil {
		t.Fatal(err)
	}
	dom, err := c.conn.DomainDefineXML(fmt.Sprintf(`<domain type="test">
		<name>reserved-path</name><memory>8192</memory><vcpu>1</vcpu><os><type>hvm</type></os>
		<devices><disk type="file" device="disk"><source file="%s"/><target dev="vda" bus="virtio"/></disk></devices>
	</domain>`, alias))
	if err != nil {
		t.Fatal(err)
	}
	defer dom.Free()
	for path, want := range map[string]bool{missing: true, filepath.Join(dir, "free.qcow2"): false} {
		inUse, err := c.StoragePathInUse("unregistered-pool", filepath.Base(path), path)
		if err != nil || inUse != want {
			t.Fatalf("StoragePathInUse(%q) = %t, %v; want %t", path, inUse, err, want)
		}
	}
}

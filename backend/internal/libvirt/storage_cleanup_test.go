package libvirt

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"testing"

	"webkvm/internal/models"
)

func TestDeleteVMDiskFilesUsesExactVolumeIdentity(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img required for backing dependency guard")
	}
	c := NewConnector(testConnURI, nil)
	if err := c.Open(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	paths := make(map[string]string)
	for pool, names := range map[string][]string{
		"authorized": {"original.qcow2", "renamed-vdb.qcow2"},
		"other":      {"original.qcow2"},
	} {
		p, err := c.conn.StoragePoolCreateXML(fmt.Sprintf(
			`<pool type="dir"><name>%s</name><target><path>%s</path></target></pool>`, pool, xmlEscape(t.TempDir())), 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			v, err := p.StorageVolCreateXML(fmt.Sprintf(
				`<volume><name>%s</name><capacity unit="bytes">4096</capacity></volume>`, name), 0)
			if err != nil {
				p.Free()
				t.Fatal(err)
			}
			path, err := v.GetPath()
			v.Free()
			if err != nil {
				p.Free()
				t.Fatal(err)
			}
			paths[pool+"/"+name] = path
		}
		p.Free()
	}

	source := paths["authorized/original.qcow2"]
	deleted, kept, err := c.DeleteVMDiskFiles([]models.DiskVolumeRef{
		{Pool: "authorized", Name: "original.qcow2", Source: source},
		{Pool: "other", Name: "original.qcow2", Source: source}, // mismatched source
	})
	if err != nil || !slices.Equal(deleted, []string{"authorized/original.qcow2"}) || !slices.Equal(kept, []string{source}) {
		t.Fatalf("cleanup returned deleted=%v, kept=%v, err=%v", deleted, kept, err)
	}
	if _, err := c.GetStorageVolume("authorized", "original.qcow2"); !errors.Is(err, ErrVolumeNotFound) {
		t.Fatalf("authorized volume still present or lookup failed: %v", err)
	}
	for _, ref := range []models.DiskVolumeRef{
		{Pool: "authorized", Name: "renamed-vdb.qcow2"},
		{Pool: "other", Name: "original.qcow2"},
	} {
		if _, err := c.GetStorageVolume(ref.Pool, ref.Name); err != nil {
			t.Errorf("unrelated volume %s/%s did not survive: %v", ref.Pool, ref.Name, err)
		}
	}
}

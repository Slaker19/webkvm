package libvirt

import (
	"testing"
	"webkvm/internal/models"
)

func TestMigrationSharedExport(t *testing.T) {
	p := models.StoragePool{Type: "netfs", Path: "/pool", State: "active", SourceHost: "nas", SourceDir: "/vol"}
	pools := []models.StoragePool{p}
	disks := []models.DiskInfo{{Device: "disk", Source: "/pool/disk"}}
	if !migrationDisksShared(disks, pools, pools) {
		t.Fatal("matching exports rejected")
	}
	if migrationDisksShared(append(disks, models.DiskInfo{Source: "/pool2/local"}), pools, pools) {
		t.Fatal("mixed disks accepted")
	}
	p.SourceHost = "other"
	if migrationDisksShared(disks, pools, []models.StoragePool{p}) {
		t.Fatal("different exports accepted")
	}
}

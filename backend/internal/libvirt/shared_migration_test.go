package libvirt

import (
	"testing"
	"webkvm/internal/models"
)

func TestMigrationSharedExport(t *testing.T) {
	p := models.StoragePool{Type: "netfs", Path: "/pool", State: "active", SourceHost: "nas", SourceDir: "/vol"}
	pools := []models.StoragePool{p}
	disks := []models.DiskInfo{{Device: "disk", Source: "/pool/disk"}}
	if _, ok := migrationDisksShared(disks, pools, pools); !ok {
		t.Fatal("matching exports rejected")
	}
	if _, ok := migrationDisksShared(append(disks, models.DiskInfo{Source: "/pool2/local"}), pools, pools); ok {
		t.Fatal("mixed disks accepted")
	}
	p.SourceHost = "other"
	if _, ok := migrationDisksShared(disks, pools, []models.StoragePool{p}); ok {
		t.Fatal("different exports accepted")
	}
}

package libvirt

import (
	"strings"
	"testing"

	"libvirt.org/go/libvirt"
)

func TestRemoteSupportsKVM(t *testing.T) {
	caps := `<capabilities><guest><arch name="x86_64"><domain type="qemu"/><domain type="kvm"/></arch></guest></capabilities>`
	got, err := remoteSupportsKVM(caps)
	if err != nil || !got {
		t.Fatalf("remoteSupportsKVM() = %v, %v; want true", got, err)
	}

	noKVM, err := remoteSupportsKVM(`<capabilities><guest><arch name="x86_64"><domain type="qemu"/></arch></guest></capabilities>`)
	if err != nil || noKVM {
		t.Fatalf("remoteSupportsKVM() = %v, %v; want false", noKVM, err)
	}
	if _, err := remoteSupportsKVM("not XML"); err == nil {
		t.Fatal("malformed capabilities XML was accepted")
	}
}

func TestMigrateFlags(t *testing.T) {
	base := libvirt.MIGRATE_PERSIST_DEST | libvirt.MIGRATE_UNDEFINE_SOURCE

	live := migrateFlags(true, false)
	if live&base != base {
		t.Fatalf("live flags missing persist/undefine base: got %b", live)
	}
	if live&libvirt.MIGRATE_LIVE == 0 || live&libvirt.MIGRATE_PEER2PEER == 0 {
		t.Fatalf("live migration must set MIGRATE_LIVE and MIGRATE_PEER2PEER: got %b", live)
	}
	if live&libvirt.MIGRATE_NON_SHARED_DISK == 0 {
		t.Fatalf("live migration without shared storage must copy disks: got %b", live)
	}
	if live&libvirt.MIGRATE_OFFLINE != 0 {
		t.Fatalf("live migration must not set MIGRATE_OFFLINE: got %b", live)
	}

	shared := migrateFlags(true, true)
	if shared&libvirt.MIGRATE_NON_SHARED_DISK != 0 {
		t.Fatalf("shared-storage live migration must not copy disks: got %b", shared)
	}

	off := migrateFlags(false, true)
	if off&base != base {
		t.Fatalf("offline flags missing base: got %b", off)
	}
	if off&libvirt.MIGRATE_NON_SHARED_DISK != 0 {
		t.Fatalf("offline migration must not copy disk storage: got %b", off)
	}
	if off&libvirt.MIGRATE_OFFLINE == 0 {
		t.Fatalf("offline migration must set MIGRATE_OFFLINE: got %b", off)
	}
	if off&libvirt.MIGRATE_LIVE != 0 || off&libvirt.MIGRATE_PEER2PEER != 0 {
		t.Fatalf("offline migration must not set LIVE/PEER2PEER: got %b", off)
	}
}

func TestMigrationCPUDefinition(t *testing.T) {
	hostCaps := `<capabilities><host><cpu><arch>x86_64</arch><model>EPYC-Rome-v5</model></cpu></host></capabilities>`
	custom := `<domain><cpu mode='custom' match='exact'><model>EPYC-Milan</model></cpu></domain>`
	if got := migrationCPUDefinition(custom, hostCaps); !strings.Contains(got, "EPYC-Milan") || !strings.HasPrefix(got, "<cpu") {
		t.Fatalf("custom CPU definition = %q", got)
	}
	passthrough := `<domain><cpu mode='host-passthrough' check='none'/></domain>`
	if got := migrationCPUDefinition(passthrough, hostCaps); !strings.Contains(got, "EPYC-Rome-v5") {
		t.Fatalf("host-passthrough CPU definition = %q", got)
	}
	if got := migrationCPUDefinition(`<domain><cpu mode='host-model' check='none'/></domain>`, hostCaps); got != "" {
		t.Fatalf("unexpanded host-model must be left to libvirt, got %q", got)
	}
	if got := extractXMLTag(`<domain><cpu mode='custom'><model>x</model></cpu></domain>`, "cpu"); got != `<cpu mode='custom'><model>x</model></cpu>` {
		t.Fatalf("extractXMLTag = %q", got)
	}
}

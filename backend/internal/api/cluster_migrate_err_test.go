package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"webkvm/internal/libvirt"
)

func TestMigrateErrorResponseIsCleanAndCoded(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		wantStatus int
		wantCode   string
	}{
		{"dest disk missing", "virError(Code=49, Domain=18, Message='Storage pool not found: no storage pool with matching target path '/tmp'')", http.StatusConflict, "migration_dest_storage_missing"},
		{"dest disk missing (qemu)", "internal error: unable to execute QEMU command 'blockdev-add': Could not open '/var/lib/x.qcow2': No such file or directory", http.StatusConflict, "migration_dest_storage_missing"},
		{"machine type unsupported", "virError(Code=67, Domain=10, Message='unsupported configuration: unsupported machine type pc-q35-11.1')", http.StatusConflict, "migration_dest_machine_unsupported"},
		{"hostdev passthrough", "virError(Code=65, Domain=10, Message='Node device not found: no node device with matching name pci_0000_01_00_0')", http.StatusConflict, "migration_hostdev_passthrough"},
		{"security label", "virError(Code=38, Domain=10, Message='unsupported configuration: Security driver model apparmor is not supported')", http.StatusConflict, "migration_security_label"},
		{"no space left", "virError(Code=38, Domain=10, Message='cannot write to /var/lib/libvirt/images/disk.qcow2: No space left on device')", http.StatusConflict, "migration_dest_no_space"},
		{"transfer failed", "virError(Code=1, Domain=10, Message='operation failed: job \\'migration out\\' failed: Broken pipe')", http.StatusBadGateway, "migration_transfer_failed"},
		{"offline while running", "offline migration requires a stopped VM", http.StatusConflict, "migration_offline_running"},
		{"virgl cannot live migrate", "virError(Code=55, Domain=10, Message='Requested operation is not valid: cannot migrate domain: virgl is not yet migratable')", http.StatusConflict, "migration_virgl_not_migratable"},
		{"video 3d unsupported", "virError(Code=67, Domain=10, Message='unsupported configuration: this QEMU doesn't support the 'virtio-vga-gl' virtio video device frontend')", http.StatusConflict, "migration_dest_video_unsupported"},
		{"spice unsupported", "virError(Code=67, Domain=10, Message='unsupported configuration: spice graphics are not supported with this QEMU')", http.StatusConflict, "migration_dest_spice_unsupported"},
		{"unsupported config fallback", "virError(Code=67, Domain=10, Message='unsupported configuration: some other QEMU device is missing')", http.StatusConflict, "migration_dest_unsupported_config"},
		{"cpu incompatible", "virError(Code=67, Domain=10, Message='unsupported configuration: guest CPU is not compatible: Host CPU does not provide required features: avx2')", http.StatusConflict, "migration_dest_cpu_incompatible"},
		{"cpu host-model mismatch", "virError(Code=9, Domain=31, Message='operation failed: guest CPU doesn't match specification: missing features: erms,vaes')", http.StatusConflict, "migration_dest_cpu_incompatible"},
		{"cpu preflight incompatible", "guest cpu is incompatible with the destination host CPU", http.StatusConflict, "migration_dest_cpu_incompatible"},
		{"network bridge missing", "virError(Code=38, Domain=10, Message='Cannot get interface MTU on 'br1': No such device')", http.StatusConflict, "migration_dest_network_missing"},
		{"firmware ovmf/tpm missing", "virError(Code=67, Domain=10, Message='operation failed: unable to find any master var store for loader: /usr/share/OVMF/OVMF_CODE_4M.fd')", http.StatusConflict, "migration_dest_firmware_missing"},
		{"storage permission/lock", "internal error: QEMU unexpectedly closed the monitor: Failed to get \"write\" lock on /mnt/kvm-shared/vm.qcow2", http.StatusConflict, "migration_storage_permission"},
		{"unsafe cache", "virError(Code=55, Domain=10, Message='Unsafe migration: Migration may lead to data corruption if disks use cache != none')", http.StatusConflict, "migration_unsafe_cache"},
		{"already exists", "virError(Code=9, Domain=10, Message='operation failed: domain 'vm1' already exists with uuid 1111')", http.StatusConflict, "migration_dest_already_exists"},
		{"no memory", "internal error: qemu unexpectedly closed the monitor: Cannot allocate memory", http.StatusConflict, "migration_dest_no_memory"},
		{"vm busy", "virError(Code=55, Domain=10, Message='Timed out during operation: cannot acquire state change lock (held by monitor=remoteDispatchDomainMigratePerform3)')", http.StatusConflict, "vm_busy"},
		{"ssh auth failed", "virError(Code=38, Domain=0, Message='Cannot recv data: Host key verification failed.: Connection reset by peer')", http.StatusBadGateway, "migration_ssh_auth_failed"},
		{"dest unreachable", "virError(Code=38, Domain=7, Message='unable to connect to server at 'kvm2:49152': Connection timed out')", http.StatusBadGateway, "migration_dest_unreachable"},
		{"unknown", "virError(Code=1, Domain=10, Message='internal error: something /secret/path odd')", http.StatusInternalServerError, "migration_failed"},
	}
	for _, c := range cases {
		st, code, msg := migrateErrorResponse(errors.New(c.raw))
		if st != c.wantStatus || code != c.wantCode {
			t.Errorf("%s: got %d %s, want %d %s", c.name, st, code, c.wantStatus, c.wantCode)
		}
		if strings.Contains(msg, "virError") || strings.Contains(msg, "Domain=") || strings.Contains(msg, "/secret/path") {
			t.Errorf("%s: raw libvirt text leaked: %q", c.name, msg)
		}
		if msg == "" {
			t.Errorf("%s: empty message", c.name)
		}
	}
}

func TestMigrateErrorNamesTheSubject(t *testing.T) {
	for want, cause := range map[string]error{
		"migration_dest_disk_exists":     libvirt.ErrMigrationDiskExists,
		"migration_not_shared":           libvirt.ErrMigrationNotShared,
		"migration_dest_network_missing": libvirt.ErrMigrationNoNetwork,
	} {
		rec := httptest.NewRecorder()
		writeMigrateError(rec, fmt.Errorf("copy: %w: /pool/web.qcow2", cause))
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusConflict || body["code"] != want || body["subject"] != "/pool/web.qcow2" || !strings.Contains(body["error"], "/pool/web.qcow2") {
			t.Errorf("got %d %v, want %s", rec.Code, body, want)
		}
	}
}

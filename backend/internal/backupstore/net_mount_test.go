package backupstore

import (
	"strings"
	"testing"
)

func TestMatchesNetworkMount(t *testing.T) {
	info := []byte(`30 20 0:40 / /backup\040share rw shared:3 - nfs4 host:/backup rw
31 20 0:41 / /backup\040share rw - tmpfs tmpfs rw
32 20 0:42 / /smb rw - cifs //host/backup rw
33 20 0:43 / /nfs rw - nfs host:/backup rw
34 20 0:44 / /smb3 rw - smb3 //host/backup rw
`)
	for _, tt := range []struct {
		id   uint64
		path string
		kind TargetType
		want bool
	}{
		{30, "/backup share", TargetNFS, true},
		{30, "/backup share/child", TargetNFS, false},
		{31, "/backup share", TargetNFS, false},
		{32, "/smb", TargetNFS, false},
		{32, "/smb", TargetSMB, true},
		{33, "/nfs", TargetNFS, true},
		{34, "/smb3", TargetSMB, true},
	} {
		if got := matchesNetworkMount(info, tt.id, tt.path, tt.kind); got != tt.want {
			t.Errorf("mount %d at %q (%s) = %t, want %t", tt.id, tt.path, tt.kind, got, tt.want)
		}
	}
}

// These lines are the journal of a real failed mount on Debian 13
// (cifs-utils 2:7.4, Samba 4.22) with a wrong password. Captured with
// `journalctl -u <unit> -o cat`, systemd bookkeeping lines included.
const realBadPasswordJournal = `Mounting mnt-audit\x2dbad\x2dtest.mount - WebKVM SMB backup target mount...
mount error(13): Permission denied
Refer to the mount.cifs(8) manual page (e.g. man mount.cifs) and kernel log messages (dmesg)
mnt-audit\x2dbad\x2dtest.mount: Mount process exited, code=exited, status=32/n/a
mnt-audit\x2dbad\x2dtest.mount: Failed with result 'exit-code'.
Failed to mount mnt-audit\x2dbad\x2dtest.mount - WebKVM SMB backup target mount.`

func TestFilterMountErrorsKeepsTheCauseOnly(t *testing.T) {
	got := filterMountErrors(realBadPasswordJournal)
	if got != "mount error(13): Permission denied" {
		t.Fatalf("filterMountErrors = %q, want only the mount.cifs error", got)
	}
}

func TestFilterMountErrorsEmptyWhenNoCause(t *testing.T) {
	journal := "Mounting x.mount...\nFailed to mount x.mount.\n"
	if got := filterMountErrors(journal); got != "" {
		t.Fatalf("filterMountErrors = %q, want empty", got)
	}
}

func TestFilterMountErrorsKeepsEachCause(t *testing.T) {
	journal := "mount error(113): No route to host\nmount error(111): Connection refused"
	got := filterMountErrors(journal)
	if !strings.Contains(got, "No route to host") || !strings.Contains(got, "Connection refused") {
		t.Fatalf("filterMountErrors = %q, want both causes", got)
	}
}

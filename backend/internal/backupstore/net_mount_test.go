package backupstore

import (
	"strings"
	"testing"
)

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

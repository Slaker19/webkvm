// Package libvirtbackup — incremental backup support via libvirt checkpoints.
//
// This package is separate from internal/libvirt to avoid an import
// cycle: backupstore needs to call these functions, and libvirt
// already imports backupstore.
//
// The flow (validated by scripts/qa/e2e-incremental.sh):
//
//  1. Create a <domaincheckpoint> with dirty bitmaps on the disks.
//  2. Live.Run starts a <domainbackup mode='push'> XML.
//  3. It waits for the job and checks that it completed.
//  4. Record the checkpoint in the chain store.
package libvirtbackup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"time"

	"webkvm/internal/sysutil"
)

// DiskTarget maps a libvirt disk device name to an output file path.
type DiskTarget struct {
	Device string // libvirt device name (e.g. "vda")
	File   string // absolute path on the local filesystem
}

// BuildBackupXML generates the <domainbackup> XML for push mode.
// If incrementalFrom is non-empty, the backup is incremental from
// that checkpoint; otherwise it is a full backup.
func BuildBackupXML(disks []DiskTarget, incrementalFrom string) string {
	var b strings.Builder
	b.WriteString("<domainbackup mode='push'>\n")
	if incrementalFrom != "" {
		fmt.Fprintf(&b, "  <incremental>%s</incremental>\n", incrementalFrom)
	}
	b.WriteString("  <disks>\n")
	for _, d := range disks {
		fmt.Fprintf(&b, "    <disk name='%s' type='file'>\n", d.Device)
		fmt.Fprintf(&b, "      <target file='%s'/>\n", d.File)
		b.WriteString("      <driver type='qcow2'/>\n")
		b.WriteString("    </disk>\n")
	}
	b.WriteString("  </disks>\n")
	b.WriteString("</domainbackup>")
	return b.String()
}

// BuildCheckpointXML generates the <domaincheckpoint> XML with
// dirty bitmaps enabled on the given disk devices.
func BuildCheckpointXML(name string, diskDevs []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<domaincheckpoint>\n  <name>%s</name>\n", name)
	if len(diskDevs) > 0 {
		b.WriteString("  <disks>\n")
		for _, dev := range diskDevs {
			fmt.Fprintf(&b, "    <disk name='%s' checkpoint='bitmap'/>\n", dev)
		}
		b.WriteString("  </disks>\n")
	}
	b.WriteString("</domaincheckpoint>")
	return b.String()
}

// GenerateCheckpointName returns a unique checkpoint name.
func GenerateCheckpointName() string {
	epoch := time.Now().Unix()
	buf := make([]byte, 4)
	_, _ = rand.Read(buf)
	return fmt.Sprintf("chk-%d-%s", epoch, hex.EncodeToString(buf))
}

// virshWait is for a VM that is locked, such as one that waits for its storage.
const virshWait = 2 * time.Minute

// ListCheckpoints returns the checkpoint names for a domain.
func ListCheckpoints(vmID string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), virshWait)
	defer cancel()
	out, err := sysutil.Stdout(ctx, "virsh", "checkpoint-list", vmID)
	if err != nil {
		return nil, fmt.Errorf("virsh checkpoint-list: %w", err)
	}

	var names []string
	lines := strings.Split(string(out), "\n")
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) >= 1 && strings.HasPrefix(fields[0], "chk-") {
			names = append(names, fields[0])
		}
	}
	return names, nil
}

// DeleteCheckpoint removes a checkpoint and its bitmap.
func DeleteCheckpoint(vmID, name string) error {
	out, err := sysutil.DefaultRunner.RunWithTimeout("virsh", virshWait, "checkpoint-delete", vmID, name)
	if err != nil {
		return fmt.Errorf("virsh checkpoint-delete: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// writeTempXML writes XML to a temp file and returns its path.
func writeTempXML(xml string) (string, error) {
	dir := os.TempDir()
	f, err := os.CreateTemp(dir, "webkvm-backup-*.xml")
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(xml); err != nil {
		return "", err
	}
	return f.Name(), nil
}

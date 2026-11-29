package ha

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"time"

	"webkvm/internal/sysutil"
)

// Proxmox VE refusal contract shared with the HTTP handlers and UI.
const (
	CodeProxmoxManaged    = "PROXMOX_MANAGED"
	ProxmoxManagedMessage = "This host is a Proxmox VE node with its own cluster stack (pmxcfs/corosync). WebKVM HA must run inside Ubuntu VMs on Proxmox with fence_pve, not directly on the PVE host. See docs/runbooks/HA-CLUSTER.md."
)

// PVEEnv parameterizes the Proxmox VE detection probes so unit tests stay
// hermetic even when executed on a live Proxmox VE host.
type PVEEnv struct {
	Runner        sysutil.CommandRunner
	ProcMounts    string
	PVEMountPoint string
	PVECorosync   string
	CorosyncConf  string
	LookPath      func(file string) (string, error)
}

// DefaultPVEEnv returns a PVEEnv wired to the real host filesystem and runner.
func DefaultPVEEnv(runner sysutil.CommandRunner) PVEEnv {
	if runner == nil {
		runner = sysutil.DefaultRunner
	}
	return PVEEnv{
		Runner:        runner,
		ProcMounts:    "/proc/mounts",
		PVEMountPoint: "/etc/pve",
		PVECorosync:   "/etc/pve/corosync.conf",
		CorosyncConf:  "/etc/corosync/corosync.conf",
		LookPath:      exec.LookPath,
	}
}

// PVEManaged reports whether this host is a Proxmox VE node with a managed
// cluster stack. Any detection error returns (false, err) so callers fail
// closed and treat err != nil as blocked.
func PVEManaged(ctx context.Context, env PVEEnv) (bool, error) {
	return pveManaged(ctx, env)
}

// pveManaged checks the three Proxmox cluster indicators:
//  1. /etc/pve mounted live in /proc/mounts or /etc/pve/corosync.conf present
//  2. systemd unit pve-cluster active (systemctl is-active pve-cluster exit 0)
//  3. pveversion in PATH AND corosync.conf present under /etc/pve or /etc/corosync
func pveManaged(ctx context.Context, env PVEEnv) (bool, error) {
	mountTarget := env.PVEMountPoint
	if mountTarget == "" {
		mountTarget = "/etc/pve"
	}

	mountsData, err := os.ReadFile(env.ProcMounts)
	if err != nil {
		return false, fmt.Errorf("pve detect: read %s: %w", env.ProcMounts, err)
	}
	for _, line := range strings.Split(string(mountsData), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == mountTarget {
			return true, nil
		}
	}

	switch _, err := os.Stat(env.PVECorosync); {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
	default:
		return false, fmt.Errorf("pve detect: stat %s: %w", env.PVECorosync, err)
	}

	if env.Runner == nil {
		return false, errors.New("pve detect: command runner unavailable")
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	out, err := env.Runner.Run(cctx, "systemctl", "is-active", "pve-cluster")
	cancel()
	state := strings.TrimSpace(string(out))
	if err == nil {
		if state != "inactive" && state != "failed" && state != "unknown" {
			return true, nil
		}
	} else {
		switch state {
		case "inactive", "failed", "unknown":
			// Definitively not running.
		case "active", "activating", "reloading", "deactivating":
			return true, nil
		default:
			return false, fmt.Errorf("pve detect: systemctl is-active pve-cluster: %w", err)
		}
	}

	if env.LookPath == nil {
		return false, errors.New("pve detect: LookPath unavailable")
	}
	if _, err := env.LookPath("pveversion"); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("pve detect: lookpath pveversion: %w", err)
	}

	switch _, err := os.Stat(env.CorosyncConf); {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("pve detect: stat %s: %w", env.CorosyncConf, err)
	}
}

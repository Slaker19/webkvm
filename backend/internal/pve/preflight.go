package pve

import (
	"context"
	"fmt"
	"strings"
)

// Check is one preflight line shown before an import starts. The page only
// enables Import when every check is OK, so a doomed migration is found in
// seconds instead of after the backup has run.
type Check struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// NodePreflightOptions describe the node-side checks for one guest.
type NodePreflightOptions struct {
	API      *APIClient
	SSH      *SSHRunner
	Node     string
	VMID     int
	Type     GuestType
	WorkBase string
}

// NodePreflightChecks verifies what only the Proxmox node can answer: the
// guest exists, its tools are installed and the temporary directory has room
// for the copy. The WebKVM-side checks (pool, name, network) live in the API
// handler because they do not touch the node.
func NodePreflightChecks(ctx context.Context, opts NodePreflightOptions) ([]Check, error) {
	if opts.API == nil || opts.SSH == nil {
		return nil, fmt.Errorf("pve: API and SSH clients are required")
	}
	guests, err := opts.API.ListGuests(ctx)
	if err != nil {
		return nil, err
	}
	guestType := opts.Type
	if guestType == "" {
		guestType = TypeQEMU
	}
	var guest *Guest
	for i := range guests {
		g := guests[i]
		if g.VMID != opts.VMID {
			continue
		}
		if opts.Node != "" && g.Node != "" && g.Node != opts.Node {
			continue
		}
		guest = &g
		break
	}
	checks := []Check{{
		ID:     "guest",
		OK:     guest != nil && guest.Type == guestType,
		Detail: guestDetail(opts.VMID, guestType, guest),
	}}
	if guest != nil && (guest.Snapshots > 0 || len(guest.SnapshotNames) > 0) {
		count := guest.Snapshots
		if count == 0 {
			count = len(guest.SnapshotNames)
		}
		detail := fmt.Sprintf("%d snapshot(s) en Proxmox: no se migran", count)
		if len(guest.SnapshotNames) > 0 {
			detail = fmt.Sprintf("%d snapshot(s) en Proxmox (%s): no se migran", count, strings.Join(guest.SnapshotNames, ", "))
		}
		checks = append(checks, Check{
			ID:     "snapshots",
			OK:     true,
			Detail: detail,
		})
	}

	base := strings.TrimSpace(opts.WorkBase)
	if base == "" {
		base = "/var/tmp"
	}
	remote, err := opts.SSH.CheckAt(ctx, base)
	if err != nil {
		return nil, err
	}
	checks = append(checks, toolsCheck(remote, guestType))
	temp := Check{ID: "temp_dir", OK: remote.Writable}
	if !remote.Writable {
		temp.Detail = fmt.Sprintf("la carpeta %s no existe o no es escribible por root", base)
	} else if guest != nil {
		var required int64
		if guestType == TypeLXC {
			required = guest.DisksGB * (1 << 30)
		} else {
			required = requiredWorkBytes(guest.DisksGB)
		}
		temp.OK = required <= 0 || remote.FreeBytes <= 0 || required <= remote.FreeBytes
		temp.Detail = fmt.Sprintf("%s: hay %s libres, se estiman %s", base,
			humanGB(remote.FreeBytes), humanGB(required))
	} else {
		temp.Detail = fmt.Sprintf("%s: hay %s libres", base, humanGB(remote.FreeBytes))
	}
	checks = append(checks, temp)
	return checks, nil
}

func guestDetail(vmid int, want GuestType, g *Guest) string {
	if g == nil {
		return fmt.Sprintf("el invitado %d no aparece en este nodo", vmid)
	}
	kind := "VM"
	if g.Type == TypeLXC {
		kind = "contenedor"
	}
	if g.Type != want {
		other := "VM"
		if want == TypeLXC {
			other = "contenedor"
		}
		return fmt.Sprintf("el invitado %d es un %s, no un %s", vmid, kind, other)
	}
	return fmt.Sprintf("%s %d · %s · %s de disco", kind, g.VMID, g.Name, humanGB(g.DisksGB<<30))
}

func toolsCheck(remote RemoteCheck, guestType GuestType) Check {
	missing := []string{}
	if guestType == TypeLXC {
		if !remote.Zstd {
			missing = append(missing, "zstd")
		}
	} else {
		if !remote.VMA {
			missing = append(missing, "vma")
		}
		if !remote.QEMUImg {
			missing = append(missing, "qemu-img")
		}
		if !remote.Zstd {
			missing = append(missing, "zstd")
		}
	}
	if len(missing) > 0 {
		return Check{ID: "tools", Detail: "falta en el nodo: " + strings.Join(missing, ", ")}
	}
	return Check{ID: "tools", OK: true, Detail: "las herramientas del nodo están instaladas"}
}

// requiredWorkBytes is the peak space a QEMU migration needs: vma extracts
// every raw disk at once and then one qcow2 is created on top.
func requiredWorkBytes(disksGB int64) int64 {
	if disksGB <= 0 {
		return 1 << 30
	}
	return disksGB*(1<<30) + 1<<30
}

func humanGB(n int64) string {
	if n <= 0 {
		return "0 GB"
	}
	gb := float64(n) / float64(1<<30)
	if gb < 10 {
		return fmt.Sprintf("%.1f GB", gb)
	}
	return fmt.Sprintf("%.0f GB", gb)
}

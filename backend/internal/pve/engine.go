package pve

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Options describe one migration.
type Options struct {
	API  *APIClient
	SSH  *SSHRunner
	Node string
	VMID int
	Type GuestType

	Name    string // destination name; empty means the source name
	Mode    string // snapshot (default) or stop
	Network string // WebKVM network the NICs attach to
	KeepMAC bool
	// WorkBase is the remote directory the temporary copy is created in. Empty
	// means /var/tmp; a node with a small root filesystem can point it at a
	// disk that has room.
	WorkBase string
	LocalDir string // where the archive is written
	// Snapshots and SnapshotNames carry the source guest's snapshot count and
	// names from the inventory. They are only used to warn: vzdump does not
	// include them.
	Snapshots     int
	SnapshotNames []string
	Progress      func(pct int, stage string)
}

// Result is the finished archive, ready to POST to /api/vms/import.
type Result struct {
	ArchivePath string
	Name        string
	Format      string
	Warnings    []string
}

func (o *Options) report(pct int, stage string) {
	if o.Progress != nil {
		o.Progress(pct, stage)
	}
}

// Import pulls one guest out of Proxmox and leaves an archive on disk.
// It never touches another guest, never deletes anything on the source except
// the temporary directory it created, and cleans that directory up even when
// it fails.
func Import(ctx context.Context, opts Options) (res Result, retErr error) {
	if opts.Mode == "" {
		opts.Mode = "snapshot"
	}
	// The mode is interpolated into a root shell script on the node, so an
	// arbitrary value is a command injection. Only the three vzdump modes
	// exist; anything else is a programming error or an attack.
	switch opts.Mode {
	case "snapshot", "suspend", "stop":
	default:
		return res, fmt.Errorf("pve: unsupported mode %q", opts.Mode)
	}
	if opts.API == nil || opts.SSH == nil {
		return res, errors.New("pve: API and SSH clients are required")
	}
	if opts.VMID <= 0 {
		return res, errors.New("pve: a vmid is required")
	}
	if opts.LocalDir == "" {
		opts.LocalDir = os.TempDir()
	}
	if err := os.MkdirAll(opts.LocalDir, 0o700); err != nil {
		return res, err
	}
	base := strings.TrimSpace(opts.WorkBase)
	if base == "" {
		base = "/var/tmp"
	}
	if err := ValidRemoteDir(base); err != nil {
		return res, err
	}

	opts.report(2, "checking")
	check, err := opts.SSH.CheckAt(ctx, base)
	if err != nil {
		return res, err
	}
	if opts.Type == TypeLXC {
		if !check.Zstd {
			return res, errors.New("the Proxmox node is missing zstd")
		}
	} else if !check.VMA || !check.QEMUImg || !check.Zstd {
		return res, fmt.Errorf("the Proxmox node is missing tools: vma=%v qemu-img=%v zstd=%v", check.VMA, check.QEMUImg, check.Zstd)
	}
	if !check.Writable {
		return res, fmt.Errorf("the Proxmox node cannot write to %s", base)
	}

	workdir, err := opts.SSH.RunScript(ctx, "mktemp -d "+shellQuote(base+"/webkvm-pve-XXXXXX")+"\n")
	if err != nil {
		return res, err
	}
	workdir = strings.TrimSpace(workdir)
	if !strings.HasPrefix(workdir, base+"/webkvm-pve-") {
		return res, fmt.Errorf("unexpected remote work directory %q", workdir)
	}
	defer func() {
		// The cleanup must run even when the request context is already
		// cancelled, or a failed migration leaves gigabytes behind.
		cctx := context.WithoutCancel(ctx)
		if _, cerr := opts.SSH.RunScript(cctx, "rm -rf "+shellQuote(workdir)+"\n"); cerr != nil {
			res.Warnings = append(res.Warnings, "no se pudo borrar el directorio temporal en el Proxmox: "+workdir)
		}
	}()

	gt := opts.Type
	if gt == "" {
		gt = TypeQEMU
	}
	if opts.Snapshots == 0 && len(opts.SnapshotNames) == 0 && opts.Node != "" {
		if snaps, serr := opts.API.GuestSnapshots(ctx, opts.Node, gt, opts.VMID); serr == nil && len(snaps) > 0 {
			opts.SnapshotNames = snaps
			opts.Snapshots = len(snaps)
		}
	}

	switch opts.Type {
	case TypeLXC:
		return importLXC(ctx, opts, workdir, check)
	case TypeQEMU, "":
		return importQEMU(ctx, opts, workdir, check)
	default:
		return res, fmt.Errorf("unsupported guest type %q", opts.Type)
	}
}

func importLXC(ctx context.Context, opts Options, workdir string, check RemoteCheck) (Result, error) {
	opts.report(10, "backup")
	out, err := opts.SSH.RunScript(ctx, fmt.Sprintf(`set -euo pipefail
W=%s
cd "$W"
vzdump %d --dumpdir "$W" --mode %s --compress zstd --remove 0
archive=$(ls vzdump-lxc-%d-*.tar.zst 2>/dev/null | head -n1)
[ -n "$archive" ] || { echo "no container archive found in $W" >&2; exit 1; }
printf 'ARCHIVE\t%%s\n' "$PWD/$archive"
`, shellQuote(workdir), opts.VMID, shellQuote(opts.Mode), opts.VMID))
	if err != nil {
		return Result{}, err
	}
	remote := fieldAfter(out, "ARCHIVE")
	if remote == "" {
		return Result{}, errors.New("the node produced no container archive")
	}
	opts.report(60, "transfer")
	local := filepath.Join(opts.LocalDir, filepath.Base(remote))
	if err := opts.SSH.Download(ctx, remote, local); err != nil {
		return Result{}, err
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = fmt.Sprintf("ct%d", opts.VMID)
	}
	opts.report(95, "done")
	var warnings []string
	if w := snapshotWarning(opts); w != "" {
		warnings = append(warnings, w)
	}
	return Result{ArchivePath: local, Name: name, Format: ".tar.zst", Warnings: warnings}, nil
}

func importQEMU(ctx context.Context, opts Options, workdir string, check RemoteCheck) (Result, error) {
	opts.report(5, "config")
	cfgRaw, err := opts.API.QEMUConfig(ctx, opts.Node, opts.VMID)
	if err != nil {
		return Result{}, err
	}
	cfg, err := ParseConfig(opts.VMID, cfgRaw)
	if err != nil {
		return Result{}, err
	}
	var needGB int64
	for _, d := range cfg.Disks {
		if !d.CDROM {
			needGB += d.SizeGB
		}
	}
	// vma extract writes every raw disk at once, then qemu-img converts them
	// one by one: the peak is all raw disks plus one qcow2.
	required := needGB*(1<<30) + 1<<30
	if check.FreeBytes > 0 && required > check.FreeBytes {
		return Result{}, fmt.Errorf("el Proxmox necesita unos %d GB libres en /var/tmp para extraer esta VM y solo tiene %d GB",
			required>>30, check.FreeBytes>>30)
	}

	opts.report(10, "backup")
	out, err := opts.SSH.RunScript(ctx, fmt.Sprintf(`set -euo pipefail
W=%s
cd "$W"
vzdump %d --dumpdir "$W" --mode %s --compress zstd --remove 0
archive=$(ls vzdump-qemu-%d-*.vma.zst 2>/dev/null | head -n1)
[ -n "$archive" ] || { echo "no archive found in $W" >&2; exit 1; }
mkdir -p "$W/out"
zstd -q -d -c "$archive" | vma extract -v - "$W/raw"
rm -f "$archive"
for f in "$W"/raw/*; do
  [ -f "$f" ] || continue
  base=$(basename "$f")
  [ "$base" = "qemu-server.conf" ] && continue
  qemu-img convert -O qcow2 -q "$f" "$W/out/$base.qcow2"
  rm -f "$f"
  printf 'DISK\t%%s\t%%s\n' "$base" "$W/out/$base.qcow2"
done
printf 'DONE\n'
`, shellQuote(workdir), opts.VMID, shellQuote(opts.Mode), opts.VMID))
	if err != nil {
		return Result{}, err
	}

	type remoteDisk struct{ dev, path string }
	var remoteDisks []remoteDisk
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(strings.TrimSpace(line), "\t")
		if len(parts) == 3 && parts[0] == "DISK" {
			remoteDisks = append(remoteDisks, remoteDisk{dev: parts[1], path: parts[2]})
		}
	}
	if len(remoteDisks) == 0 {
		return Result{}, errors.New("the archive contained no disks to convert")
	}

	// The configuration inside the archive describes exactly the disks that
	// were dumped, so it is preferred over the live API config: a guest that
	// changed between the two would otherwise reference a disk that is not
	// there.
	confPath := filepath.Join(opts.LocalDir, "qemu-server.conf")
	devMap := map[string]string{}
	if err := opts.SSH.Download(ctx, workdir+"/raw/qemu-server.conf", confPath); err == nil {
		if fromArchive, cerr := parseConfFile(confPath); cerr == nil && len(fromArchive) > 0 {
			if parsed, perr := ParseConfig(opts.VMID, fromArchive); perr == nil {
				cfg = parsed
			}
		}
		// The archive states which device belongs to which config key; trust
		// it over the name, which vma decorates (disk-drive-scsi0.raw).
		if m := parseQmdumpMap(confPath); len(m) > 0 {
			devMap = m
		}
	}
	_ = os.Remove(confPath)

	opts.report(65, "transfer")
	var disks []DiskFile
	var localDisks []localDisk
	var warnings []string
	for i, rd := range remoteDisks {
		dev := devnameFromFile(rd.dev)
		key := devMap[dev]
		if key == "" {
			key = configKeyFromDevname(dev)
		}
		if key == "efidisk0" || key == "tpmstate0" {
			// Firmware and TPM state are not guest disks; the destination
			// gets fresh ones.
			continue
		}
		src := cfg.diskByKey(key)
		if src == nil {
			warnings = append(warnings, fmt.Sprintf("el disco %s del archivo no aparece en la configuración; se omite", key))
			continue
		}
		if src.CDROM {
			continue
		}
		local := filepath.Join(opts.LocalDir, fmt.Sprintf("%s-%d.qcow2", sanitizeFilePart(key), i))
		if err := opts.SSH.Download(ctx, rd.path, local); err != nil {
			return Result{}, err
		}
		disks = append(disks, DiskFile{Bus: src.Bus, Key: key, Path: local, Format: "qcow2", ReadOnly: src.ReadOnly})
		localDisks = append(localDisks, localDisk{Path: local, Key: key})
	}
	defer func() {
		for _, d := range localDisks {
			os.Remove(d.Path)
		}
	}()
	if len(disks) == 0 {
		return Result{}, errors.New("no usable disk was found for this guest")
	}
	sort.SliceStable(disks, func(i, j int) bool { return disks[i].Key < disks[j].Key })

	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = cfg.Name
	}
	if !nameRE.MatchString(name) {
		return Result{}, fmt.Errorf("el nombre %q no es válido para el destino; indica otro", name)
	}

	opts.report(85, "build")
	xmlStr, err := cfg.DomainXML(XMLOpts{Name: name, Disks: disks, Network: opts.Network, KeepMAC: opts.KeepMAC})
	if err != nil {
		return Result{}, err
	}
	warnings = append(warnings, cfg.Warnings()...)
	if w := snapshotWarning(opts); w != "" {
		warnings = append(warnings, w)
	}

	archivePath := filepath.Join(opts.LocalDir, name+".tar.zst")
	if err := writeArchive(ctx, archivePath, xmlStr, localDisks); err != nil {
		return Result{}, err
	}
	opts.report(100, "done")
	return Result{ArchivePath: archivePath, Name: name, Format: ".tar.zst", Warnings: warnings}, nil
}

func (c Config) diskByKey(key string) *Disk {
	for i := range c.Disks {
		if c.Disks[i].Key == key {
			return &c.Disks[i]
		}
	}
	return nil
}

func fieldAfter(out, tag string) string {
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(strings.TrimSpace(line), "\t")
		if len(parts) == 2 && parts[0] == tag {
			return parts[1]
		}
	}
	return ""
}

// ValidRemoteDir keeps an operator-supplied directory a plain absolute path.
// It reaches a shell command on the node, so anything else is refused.
func ValidRemoteDir(dir string) error {
	if !path.IsAbs(dir) || path.Clean(dir) != dir {
		return fmt.Errorf("invalid remote work directory %q", dir)
	}
	for _, r := range dir {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '/', r == '.', r == '_', r == '-':
		default:
			return fmt.Errorf("invalid remote work directory %q", dir)
		}
	}
	return nil
}

func snapshotWarning(opts Options) string {
	count := opts.Snapshots
	if len(opts.SnapshotNames) > count {
		count = len(opts.SnapshotNames)
	}
	if count <= 0 {
		return ""
	}
	if len(opts.SnapshotNames) > 0 {
		return fmt.Sprintf("El invitado tiene %d snapshot(s) en Proxmox (%s): no se migran.", count, strings.Join(opts.SnapshotNames, ", "))
	}
	return fmt.Sprintf("El invitado tiene %d snapshot(s) en Proxmox: no se migran.", count)
}

// shellQuote single-quotes a value for safe interpolation into a bash script.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func sanitizeFilePart(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := b.String()
	if out == "" {
		return "disk"
	}
	return out
}

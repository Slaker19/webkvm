package libvirt

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"libvirt.org/go/libvirt"

	"webkvm/internal/backupstore"
	"webkvm/internal/nodes"
	"webkvm/internal/sysutil"
)

// ErrMigrationDiskExists is a disk that the migration would have overwritten:
// libvirt copies onto a file with the same path if the destination has one.
var ErrMigrationDiskExists = errors.New("the destination node already has a file at the path of the disk")

// ErrMigrationNoNetwork is a network of the VM that the destination does not
// have. libvirt moves a VM that is off all the same, and there it cannot start.
var ErrMigrationNoNetwork = errors.New("the destination node does not have the network")

// Shell runs commands on a node as root.
type Shell interface {
	RunWithInput(ctx context.Context, cmd, input string, timeout time.Duration) (string, error)
	Close() error
}

type localShell struct{ run sysutil.InputCommandRunner }

func (s localShell) RunWithInput(ctx context.Context, cmd, input string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := s.run.RunInput(ctx, "sh", []byte(input), "-c", cmd)
	return string(out), err
}

func (localShell) Close() error { return nil }

// SetShell gives the pool the way to run commands on the other nodes. A
// migration needs it for the files of a VM that libvirt leaves behind.
func (p *Pool) SetShell(remote func(nodes.Node) (Shell, error)) { p.shell = remote }

func (p *Pool) nodeShell(n nodes.Node) (Shell, error) {
	if n.IsLocal() {
		run, ok := sysutil.DefaultRunner.(sysutil.InputCommandRunner)
		if !ok {
			return nil, errors.New("no local command runner")
		}
		return localShell{run}, nil
	}
	if p.shell == nil {
		return nil, errors.New("no SSH access to node " + n.Name)
	}
	sh, err := p.shell(n)
	if err != nil {
		return nil, err // sh may be a nil pointer, which is not a nil Shell
	}
	return sh, nil
}

const (
	shellTimeout = 30 * time.Second
	swtpmDir     = "/var/lib/libvirt/swtpm"
)

// seedRe matches the cloud-init CDs that WebKVM makes, wherever its data is.
var seedRe = regexp.MustCompile(`^/(?:[^/]+/)*cloudinit/(?:vm|seed)-[^/]+\.iso$`)

func isSeed(path string) bool { return seedRe.MatchString(path) && filepath.Clean(path) == path }

// migratedXML is what matters here of the definition of a VM.
type migratedXML struct {
	Name  string `xml:"name"`
	UUID  string `xml:"uuid"`
	Disks []struct {
		Device string `xml:"device,attr"`
		Source struct {
			File string `xml:"file,attr"`
		} `xml:"source"`
		ReadOnly  *struct{} `xml:"readonly"`
		Shareable *struct{} `xml:"shareable"`
	} `xml:"devices>disk"`
	TPM []struct {
		Backend struct {
			Type string `xml:"type,attr"`
		} `xml:"backend"`
	} `xml:"devices>tpm"`
	NICs []struct {
		Type   string `xml:"type,attr"`
		Source struct {
			Bridge  string `xml:"bridge,attr"`
			Dev     string `xml:"dev,attr"`
			Network string `xml:"network,attr"`
		} `xml:"source"`
	} `xml:"devices>interface"`
}

// CheckMigrationNetworks fails with ErrMigrationNoNetwork if dst does not have
// a network of the VM. If it cannot look there, the migration goes on.
func (p *Pool) CheckMigrationNetworks(ctx context.Context, src, dst nodes.Node, id string) error {
	s, err := p.Connector(ctx, src)
	if err != nil {
		return err
	}
	d, err := p.Connector(ctx, dst)
	if err != nil {
		return err
	}
	return p.checkNetworks(ctx, s, d, dst, id)
}

func (p *Pool) checkNetworks(ctx context.Context, s, d *Connector, dst nodes.Node, id string) error {
	conn := d.Get()
	if s.Get() == nil || conn == nil { // the migration tells why
		return nil
	}
	dom, err := s.lookupDomain(id)
	if err != nil {
		return err
	}
	defer func() { _ = dom.Free() }()
	desc, err := dom.GetXMLDesc(0)
	if err != nil {
		return err
	}
	var def migratedXML
	if err := xml.Unmarshal([]byte(desc), &def); err != nil {
		return err
	}
	const sysNet = "/sys/class/net/"
	var devs []string
	for _, nic := range def.NICs {
		dev := ""
		switch nic.Type {
		case "bridge":
			dev = nic.Source.Bridge
		case "direct":
			dev = nic.Source.Dev
		case "network":
			network, err := conn.LookupNetworkByName(nic.Source.Network)
			if err != nil {
				var lerr libvirt.Error
				if errors.As(err, &lerr) && lerr.Code == libvirt.ERR_NO_NETWORK {
					return fmt.Errorf("%w: %s", ErrMigrationNoNetwork, nic.Source.Network)
				}
				continue
			}
			_ = network.Free()
		}
		if dev != "" {
			devs = append(devs, sysNet+dev)
		}
	}
	if len(devs) == 0 {
		return nil
	}
	sh, err := p.nodeShell(dst)
	if err != nil {
		slog.Warn("vm_migration_networks_unchecked", "node", dst.Name, "err", err)
		return nil
	}
	defer func() { _ = sh.Close() }()
	out, err := runScript(ctx, sh, existingScript, "", devs)
	if err != nil {
		slog.Warn("vm_migration_networks_unchecked", "node", dst.Name, "err", err)
		return nil
	}
	if missing := without(devs, lines(out)); len(missing) > 0 {
		return fmt.Errorf("%w: %s", ErrMigrationNoNetwork, strings.TrimPrefix(missing[0], sysNet))
	}
	return nil
}

// movedFiles tells which files of a VM each node has for itself: the ones that
// libvirt does not manage and, if a migration copies them, its disks.
func movedFiles(domainXML string, copyDisks bool) (own, disks []string, err error) {
	var d migratedXML
	if err := xml.Unmarshal([]byte(domainXML), &d); err != nil {
		return nil, nil, err
	}
	for _, disk := range d.Disks {
		switch file := disk.Source.File; {
		case file == "":
		case disk.Device == "cdrom":
			if isSeed(file) {
				own = append(own, file)
			}
		case copyDisks && (disk.Device == "" || disk.Device == "disk") && disk.ReadOnly == nil && disk.Shareable == nil:
			disks = append(disks, file)
		}
	}
	if vars := backupstore.NVRAMPath(domainXML); vars != "" && filepath.Dir(vars) == nvramDir {
		own = append(own, vars)
	}
	for _, tpm := range d.TPM {
		if tpm.Backend.Type == "emulator" && d.UUID != "" && filepath.Base(d.UUID) == d.UUID {
			own = append(own, filepath.Join(swtpmDir, d.UUID))
		}
	}
	return own, disks, nil
}

// quoted writes the paths as arguments for a shell.
func quoted(paths []string) string {
	var b strings.Builder
	for _, p := range paths {
		b.WriteString(" '" + strings.ReplaceAll(p, "'", `'\''`) + "'")
	}
	return b.String()
}

// Each script gets the paths as its arguments.
const (
	existingScript = `for f; do if [ -e "$f" ] || [ -L "$f" ]; then printf '%s\n' "$f"; fi; done`
	packScript     = `for f; do shift; [ ! -e "$f" ] || set -- "$@" "${f#/}"; done; [ $# -gt 0 ] || exit 0; ` +
		`t=$(mktemp) || exit 1; tar -C / -czf "$t" "$@" && base64 "$t"; r=$?; rm -f "$t"; exit $r`
	// The CDs hold credentials: nobody else may list their names.
	unpackScript = `umask 022; for f; do d=${f%/*}; [ -d "$d" ] || { mkdir -p "${d%/*}" && mkdir -m 711 "$d"; } || exit 1; done; ` +
		`base64 -d | tar -C / -xzf - || exit 1; ` +
		`for f; do case $f in *.iso) chown root:root "$f";; esac; done; ` +
		`if command -v restorecon >/dev/null 2>&1; then restorecon -RF "$@" >/dev/null 2>&1; fi; exit 0`
	removeScript = `rm -rf -- "$@"`
)

func runScript(ctx context.Context, sh Shell, script, input string, paths []string) (string, error) {
	out, err := sh.RunWithInput(ctx, "set --"+quoted(paths)+"; "+script, input, shellTimeout)
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(out))
	}
	return out, nil
}

func lines(out string) []string {
	return strings.FieldsFunc(out, func(r rune) bool { return r == '\n' })
}

func without(paths, drop []string) []string {
	skip := map[string]bool{}
	for _, p := range drop {
		skip[p] = true
	}
	var rest []string
	for _, p := range paths {
		if !skip[p] {
			rest = append(rest, p)
		}
	}
	return rest
}

// migrationFiles moves the files of a VM along with it.
type migrationFiles struct {
	src, dst   *Connector
	from, to   Shell
	openSource func() (Shell, error)
	uuid       string
	// What the destination did not have before. The rest stays where it is on
	// both sides: it may be the same file, on storage that they share.
	own, disks []string
}

func (m *migrationFiles) close() {
	for _, sh := range []Shell{m.from, m.to} {
		if sh != nil {
			_ = sh.Close()
		}
	}
}

// takeFiles copies to the destination what libvirt leaves behind, and refuses
// if the migration would overwrite something there. finish has to be called
// with the result of the migration.
func (p *Pool) takeFiles(ctx context.Context, s, d *Connector, src, dst nodes.Node, id string, live, shared bool) (_ *migrationFiles, err error) {
	if s.Get() == nil || d.Get() == nil { // the migration tells why
		return &migrationFiles{}, nil
	}
	dom, err := s.lookupDomain(id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dom.Free() }()
	var flags libvirt.DomainXMLFlags
	if !live {
		flags = libvirt.DOMAIN_XML_INACTIVE
	}
	desc, err := dom.GetXMLDesc(flags)
	if err != nil {
		return nil, err
	}
	m := &migrationFiles{src: s, dst: d, openSource: func() (Shell, error) { return p.nodeShell(src) }}
	if m.uuid, err = dom.GetUUIDString(); err != nil {
		return nil, err
	}
	own, disks, err := movedFiles(desc, live && !shared)
	if err != nil || len(own)+len(disks) == 0 {
		return m, err
	}
	defer func() {
		if err != nil {
			m.close()
		}
	}()
	if m.to, err = p.nodeShell(dst); err != nil {
		return nil, err
	}
	out, err := runScript(ctx, m.to, existingScript, "", append(append([]string{}, own...), disks...))
	if err != nil {
		return nil, fmt.Errorf("look at the files of %s: %w", dst.Name, err)
	}
	there := lines(out)
	for _, disk := range disks {
		if len(without([]string{disk}, there)) == 0 {
			return nil, fmt.Errorf("%w: %s", ErrMigrationDiskExists, disk)
		}
	}
	// A CD never changes: the one that is there is the same one. The variables
	// and the TPM may be from the last time that the VM was on that node, or of
	// another VM. QEMU sends them if the VM is running.
	var take []string
	for _, path := range own {
		if isSeed(path) || !live {
			take = append(take, path)
		}
	}
	for _, path := range there {
		if isSeed(path) {
			take = without(take, []string{path})
			continue
		}
		user, err := d.fileUser(path, m.uuid)
		if err != nil {
			return nil, err
		}
		if user != "" {
			return nil, fmt.Errorf("%w: %s, of %s", ErrMigrationDiskExists, path, user)
		}
	}
	m.own, m.disks = without(own, there), disks
	if len(take) == 0 {
		return m, nil
	}
	if m.from, err = m.openSource(); err != nil {
		return nil, err
	}
	data, err := runScript(ctx, m.from, packScript, "", take)
	if err != nil {
		return nil, fmt.Errorf("read the files of the VM: %w", err)
	}
	if data == "" {
		return m, nil
	}
	if _, err = runScript(ctx, m.to, unpackScript, data, take); err != nil {
		m.undo()
		return nil, fmt.Errorf("copy the files of the VM to %s: %w", dst.Name, err)
	}
	return m, nil
}

// fileUser returns the VM that has the file in its definition, or the VM that
// has the UUID.
func (c *Connector) fileUser(path, uuid string) (string, error) {
	domains, err := c.conn.ListAllDomains(0)
	if err != nil {
		return "", err
	}
	user := ""
	for i := range domains {
		desc, derr := domains[i].GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
		name, _ := domains[i].GetName()
		id, _ := domains[i].GetUUIDString()
		_ = domains[i].Free()
		if derr != nil && !isNoDomainErr(derr) {
			err = derr
		}
		if id == uuid || strings.Contains(desc, xmlEscape(path)) {
			user = name
		}
	}
	if user != "" {
		return user, nil
	}
	return "", err
}

// has tells whether the node has the VM. An error means that nobody knows.
func (c *Connector) has(uuid string) (bool, error) {
	conn := c.Get()
	if conn == nil {
		return false, errNoConnection
	}
	dom, err := conn.LookupDomainByUUIDString(uuid)
	if err == nil {
		return true, dom.Free()
	}
	if isNoDomainErr(err) {
		return false, nil
	}
	return false, err
}

func (m *migrationFiles) undo() {
	if len(m.own) == 0 {
		return
	}
	if _, err := runScript(context.Background(), m.to, removeScript, "", m.own); err != nil {
		slog.Warn("vm_migration_files_left", "uuid", m.uuid, "paths", m.own, "err", err)
	}
}

// finish removes the copies that are no longer needed: the ones of the source
// if the VM has moved, the ones of the destination if it has not. If it is not
// clear where the VM is, both stay.
func (m *migrationFiles) finish(migrated bool) {
	defer m.close()
	if len(m.own)+len(m.disks) == 0 {
		return
	}
	here, err := m.src.has(m.uuid)
	there, terr := m.dst.has(m.uuid)
	if err != nil || terr != nil || here == there || migrated != there {
		slog.Warn("vm_migration_files_kept", "uuid", m.uuid, "on_source", here, "on_destination", there, "err", errors.Join(err, terr))
		return
	}
	if !migrated {
		m.undo()
		// The migration has just made these: they were not there before.
		for _, disk := range m.disks {
			if err := m.dst.removeVolume(disk); err != nil {
				slog.Warn("vm_migration_disk_left", "uuid", m.uuid, "path", disk, "err", err)
			}
		}
		return
	}
	for _, path := range m.disks {
		if err := m.src.removeMoved(path, m.src.removeMovedDisk); err != nil {
			slog.Warn("vm_migration_source_kept", "uuid", m.uuid, "path", path, "err", err)
		}
	}
	for _, path := range m.own {
		if err := m.src.removeMoved(path, m.removeFromSource); err != nil {
			slog.Warn("vm_migration_source_kept", "uuid", m.uuid, "path", path, "err", err)
		}
	}
}

func (m *migrationFiles) removeFromSource(path string) error {
	if m.from == nil {
		var err error
		if m.from, err = m.openSource(); err != nil {
			return err
		}
	}
	_, err := runScript(context.Background(), m.from, removeScript, "", []string{path})
	return err
}

// removeMoved removes a file of a VM that is now on another node, unless
// something else on this one still needs it.
func (c *Connector) removeMoved(path string, remove func(string) error) error {
	if isSeed(path) {
		seedReferencesMu.Lock()
		defer seedReferencesMu.Unlock()
	}
	sources, err := c.collectDiskSources(true)
	if err != nil {
		return err
	}
	user, err := c.fileUser(path, "")
	if err != nil {
		return err
	}
	if user != "" || sources.paths[sources.pathKey(path)] {
		return errors.New("another VM or a snapshot uses it")
	}
	return remove(path)
}

func (c *Connector) removeMovedDisk(path string) error {
	built, err := c.imagesOn(path)
	if err != nil {
		return err
	}
	if len(built) > 0 {
		return fmt.Errorf("other disks are built on it: %s", strings.Join(built, ", "))
	}
	return c.removeVolume(path)
}

// imagesOn is builtOn for any node: of another one it knows what libvirt says.
func (c *Connector) imagesOn(paths ...string) ([]string, error) {
	if !c.isRemote() {
		return c.builtOn(paths...)
	}
	conn := c.Get()
	if conn == nil {
		return nil, fmt.Errorf("%w: %w", ErrBackingCheckUnavailable, errNoConnection)
	}
	pools, err := conn.ListAllStoragePools(0)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBackingCheckUnavailable, err)
	}
	var built []string
	for i := range pools {
		found, perr := c.volumesOn(&pools[i], paths)
		_ = pools[i].Free()
		built, err = append(built, found...), errors.Join(err, perr)
	}
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrBackingCheckUnavailable, err)
	}
	return c.notRaw(built), err
}

func (c *Connector) volumesOn(pool *libvirt.StoragePool, paths []string) ([]string, error) {
	ref, err := readPool(pool)
	if err != nil {
		return nil, err
	}
	if !ref.active {
		return nil, c.shareMounted(ref)
	}
	if err := c.rescan(pool); err != nil {
		return nil, err
	}
	vols, err := pool.ListAllStorageVolumes(0)
	if err != nil {
		return nil, err
	}
	var built []string
	for i := range vols {
		desc, verr := vols[i].GetXMLDesc(0)
		_ = vols[i].Free()
		var v volumeXML
		if verr == nil {
			v, verr = parseVolume(desc)
		}
		if err = errors.Join(err, verr); v.Backing != "" && slices.Contains(paths, v.Backing) {
			built = append(built, v.Path)
		}
	}
	return built, err
}

// removeVolume removes the volume with that path, if there is one.
func (c *Connector) removeVolume(path string) error {
	vol, err := c.conn.LookupStorageVolByPath(path)
	if errors.Is(err, libvirt.ERR_NO_STORAGE_VOL) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = vol.Free() }()
	return vol.Delete(libvirt.STORAGE_VOL_DELETE_NORMAL)
}

// ownBases makes the disks of a VM independent of the images that only its node
// has. A migration with shared storage leaves the disks where they are, so on
// the other node nothing else may be missing.
func (p *Pool) ownBases(ctx context.Context, s, d *Connector, src nodes.Node, id string, live bool) error {
	if s.Get() == nil || d.Get() == nil {
		return nil
	}
	dom, err := s.lookupDomain(id)
	if err != nil {
		return err
	}
	defer func() { _ = dom.Free() }()
	desc, err := dom.GetXMLDesc(0)
	if err != nil {
		return err
	}
	_, disks, err := movedFiles(desc, true)
	if err != nil {
		return err
	}
	// Snapshots would lose the data of the image, and libvirt does not migrate
	// a VM that has any.
	if n, err := dom.SnapshotNum(0); err != nil || n > 0 {
		return err
	}
	here, err := s.ListStoragePools()
	if err != nil {
		return err
	}
	there, err := d.ListStoragePools()
	if err != nil {
		return err
	}
	for _, disk := range disks {
		if !sharedPath(disk, here, there) {
			return nil // the migration refuses
		}
		base, err := s.backingOf(disk)
		for ; err == nil && base != "" && sharedPath(base, here, there); base, err = s.backingOf(base) {
		}
		if err != nil {
			return err
		}
		if base == "" {
			continue
		}
		slog.Info("vm_migration_disk_made_independent", "path", disk, "base", base)
		if live {
			err = pullBlocks(ctx, dom, disk)
		} else {
			err = p.rebase(ctx, src, disk)
		}
		if err != nil {
			return fmt.Errorf("copy into %s the image that it is built on: %w", disk, err)
		}
		s.rescanPoolOf(disk)
	}
	return nil
}

// rescanPoolOf makes libvirt read again what it knows about a volume.
func (c *Connector) rescanPoolOf(path string) {
	conn := c.Get()
	if conn == nil {
		return
	}
	vol, err := conn.LookupStorageVolByPath(path)
	if err != nil {
		return
	}
	defer func() { _ = vol.Free() }()
	if pool, err := vol.LookupPoolByVolume(); err == nil {
		_ = c.rescan(pool)
		_ = pool.Free()
	}
}

// backingOf returns the image that a volume is built on, or "".
func (c *Connector) backingOf(path string) (string, error) {
	vol, err := c.conn.LookupStorageVolByPath(path)
	if errors.Is(err, libvirt.ERR_NO_STORAGE_VOL) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = vol.Free() }()
	desc, err := vol.GetXMLDesc(0)
	if err != nil {
		return "", err
	}
	v, err := parseVolume(desc)
	return v.Backing, err
}

type volumeXML struct {
	Path    string `xml:"target>path"`
	Backing string `xml:"backingStore>path"`
}

func parseVolume(desc string) (v volumeXML, err error) {
	err = xml.Unmarshal([]byte(desc), &v)
	return v, err
}

// pullBlocks copies into the disk of a running VM the images below it.
func pullBlocks(ctx context.Context, dom *libvirt.Domain, disk string) error {
	if err := dom.BlockPull(disk, 0, 0); err != nil {
		return err
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		job, err := dom.GetBlockJobInfo(disk, 0)
		if err != nil {
			return err
		}
		if job.Type == libvirt.DOMAIN_BLOCK_JOB_TYPE_UNKNOWN { // there is none
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), dom.BlockJobAbort(disk, 0))
		case <-tick.C:
		}
	}
}

// rebase does the same to a disk that nothing is using.
func (p *Pool) rebase(ctx context.Context, n nodes.Node, disk string) error {
	sh, err := p.nodeShell(n)
	if err != nil {
		return err
	}
	defer func() { _ = sh.Close() }()
	out, err := sh.RunWithInput(ctx, "qemu-img rebase -f qcow2 -b ''"+quoted([]string{disk}), "", sysutil.DiskTimeout)
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(out))
	}
	return nil
}

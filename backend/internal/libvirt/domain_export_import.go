package libvirt

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	libvirt "libvirt.org/go/libvirt"
	"webkvm/internal/backupstore"
	"webkvm/internal/fsutil"
	"webkvm/internal/imgsafe"
	"webkvm/internal/libvirtbackup"
	"webkvm/internal/models"
	"webkvm/internal/netfile"
	"webkvm/internal/sysutil"
)

var cloneNames sync.Map

// CloneDomain duplicates a domain into a new one named req.Name. The
// source VM must be shut off — a running qcow2 file can't be safely
// read by qemu-img while QEMU holds the write lock, and a copy taken
// mid-write would be corrupt.
//
// Every <disk device='disk'> is cloned (not just the first one, the
// historical behavior): each gets its own new file in req.Pool (or
// the default disk pool), named "<newName>[-N].qcow2".
//
//   - req.Linked=true: the new disk is a qcow2 overlay with the
//     source disk as backing file (qemu-img create -b/-F). Near
//     instant, minimal extra space, but the clone depends on the
//     source disk continuing to exist — deleting/moving/resizing the
//     source breaks it. Only valid for qcow2 sources.
//   - req.Linked=false (default): a fully independent copy via
//     qemu-img convert. Slower, uses full disk space, no dependency.
func (c *Connector) CloneDomain(id string, req models.CloneVMRequest) (_ models.VM, retErr error) {
	if c.isRemote() {
		return models.VM{}, fmt.Errorf("KVM cloning is only supported on the WebKVM server managing the source disks")
	}
	newName := req.Name
	if !diskBasename(newName) || strings.Contains(newName, "\\") || strings.Contains(newName, "..") {
		return models.VM{}, fmt.Errorf("invalid VM name %q", newName)
	}
	if _, busy := cloneNames.LoadOrStore(newName, struct{}{}); busy {
		return models.VM{}, fmt.Errorf("clone target %q is already being created: %w", newName, os.ErrExist)
	}
	defer cloneNames.Delete(newName)
	poolName := req.Pool
	if poolName == "" {
		poolName = c.DiskPoolName()
	}
	poolPath, err := c.activeDiskPoolPath(poolName, false)
	if err != nil {
		return models.VM{}, fmt.Errorf("get pool path: %w", err)
	}
	dom, err := c.lookupDomain(id)
	if err != nil {
		return models.VM{}, err
	}
	defer dom.Free()
	release, err := c.shareDisksBriefly(context.Background(), id)
	if err != nil {
		return models.VM{}, err
	}
	defer release()
	if err := c.canBeBase(dom); err != nil {
		return models.VM{}, err
	}
	if req.Linked {
		if on, err := dom.GetAutostart(); err != nil {
			return models.VM{}, fmt.Errorf("check clone source autostart: %w", err)
		} else if on {
			return models.VM{}, ErrSourceAutostarts
		}
	}
	if existing, err := c.conn.LookupDomainByName(newName); err == nil {
		existing.Free()
		return models.VM{}, fmt.Errorf("domain %q already exists: %w", newName, os.ErrExist)
	} else if !isNoDomainErr(err) {
		return models.VM{}, fmt.Errorf("check clone target: %w", err)
	}

	xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		xmlDesc, _ = dom.GetXMLDesc(0)
	}
	if xmlDesc == "" {
		return models.VM{}, fmt.Errorf("cannot get domain XML")
	}

	newUUID := uuid.New().String()

	xmlDesc = regexp.MustCompile(`<name>[^<]+</name>`).ReplaceAllStringFunc(xmlDesc, func(string) string {
		return "<name>" + xmlEscape(newName) + "</name>"
	})
	xmlDesc = regexp.MustCompile(`<uuid>[^<]+</uuid>`).ReplaceAllString(xmlDesc, "<uuid>"+newUUID+"</uuid>")
	xmlDesc = regexp.MustCompile(`<title>[^<]*</title>`).ReplaceAllString(xmlDesc, "")
	// Remove MAC addresses so libvirt generates new ones
	xmlDesc = regexp.MustCompile(`<mac\b[^/]*/>\s*`).ReplaceAllString(xmlDesc, "")
	vars, err := backupstore.ReadNVRAM(xmlDesc)
	if err != nil {
		return models.VM{}, fmt.Errorf("read the UEFI variables: %w", err)
	}
	c.freeNVRAM(newName)
	xmlDesc = withoutNVRAMFile(xmlDesc)
	xmlDesc = rewriteImportNetwork(xmlDesc, req.Network, c.bridgeExists(req.Network))

	pool, err := os.OpenRoot(poolPath)
	if err != nil {
		return models.VM{}, fmt.Errorf("open clone pool: %w", err)
	}
	defer pool.Close()

	published := make(map[string]*os.File)
	keepDisks := false
	defer func() {
		for name, disk := range published {
			if !keepDisks {
				retErr = errors.Join(retErr, removePublishedDisk(pool, name, disk))
			}
			disk.Close()
		}
		if !keepDisks && len(published) > 0 {
			if err := c.RefreshPool(poolName); err != nil {
				slog.Warn("clone_pool_refresh_failed", "pool", poolName, "err", err.Error())
			}
		}
	}()

	// Rewrite each disk block in place so repeated sources and other
	// devices referring to the same file remain distinguishable.
	diskRe := regexp.MustCompile(`<disk\b[^>]+device='disk'[^>]*>[\s\S]*?</disk>`)
	var cloneErr error
	xmlDesc = diskRe.ReplaceAllStringFunc(xmlDesc, func(block string) string {
		if cloneErr != nil {
			return block
		}
		definition, err := parseStrict([]byte(block))
		if err != nil {
			cloneErr = err
			return block
		}
		source := definition.child("source")
		if source == nil {
			cloneErr = fmt.Errorf("KVM cloning requires file-backed disks")
			return block
		}
		sourcePath := mustAttr(source, "file")
		if sourcePath == "" {
			cloneErr = fmt.Errorf("KVM cloning requires file-backed disks")
			return block
		}
		name := newName + ".qcow2"
		if len(published) > 0 {
			name = fmt.Sprintf("%s-%d.qcow2", newName, len(published)+1)
		}
		format := ""
		if driver := definition.child("driver"); driver != nil {
			format = mustAttr(driver, "type")
		}
		if format == "" {
			format = "qcow2"
		}
		disk, err := publishDisk(pool, name, func(staged string) error {
			return writeCloneDisk(sourcePath, staged, format, req.Linked)
		})
		if err != nil {
			cloneErr = fmt.Errorf("clone disk %s: %w", filepath.Base(sourcePath), err)
			return block
		}
		published[name] = disk
		source.setAttr("file", filepath.Join(poolPath, name))
		// Let libvirt discover the new chain from the published disk.
		definition.Kids = dropKids(definition.Kids, "backingStore")
		source.Kids = dropKids(source.Kids, "dataStore")
		var updated strings.Builder
		definition.serialize(&updated, 0)
		return updated.String()
	})
	if cloneErr != nil {
		return models.VM{}, cloneErr
	}

	if len(published) > 0 {
		if err := c.RefreshPool(poolName); err != nil {
			slog.Warn("clone_pool_refresh_failed", "pool", poolName, "err", err.Error())
		}
		for name, disk := range published {
			if !diskPathMatches(filepath.Join(poolPath, name), disk) {
				return models.VM{}, fmt.Errorf("published clone disk %q no longer matches the pool path", name)
			}
		}
	}

	// The copy may have taken hours. If the source is still there, so are its
	// cloud-init CD, which the clone has too, and the disks under a linked one.
	seedReferencesMu.RLock()
	defer seedReferencesMu.RUnlock()
	if req.Linked {
		err = c.canBeBase(dom)
	} else {
		_, _, err = dom.GetState()
	}
	if err != nil {
		return models.VM{}, err
	}
	newDom, err := c.defineDomain(xmlDesc, TrustedDomain)
	if err != nil {
		var lookupErr error
		newDom, lookupErr = c.conn.LookupDomainByUUIDString(newUUID)
		if lookupErr != nil {
			// A lost RPC reply cannot prove that the disks are unused.
			keepDisks = !isNoDomainErr(lookupErr)
			return models.VM{}, fmt.Errorf("define cloned domain: %w", err)
		}
	}
	keepDisks = true
	defer newDom.Free()
	if vars != nil {
		if err := giveNVRAM(newDom, vars); err != nil {
			slog.Warn("clone_uefi_variables_not_copied", "vm", newName, "err", err)
		}
	}

	return c.domainToVM(newDom)
}

// writeCloneDisk writes to a private staging path. When linked is
// true and format is qcow2, it creates a copy-on-write overlay
// backed by srcPath (near-instant); otherwise it makes a fully
// independent copy with qemu-img convert (linked is silently ignored
// for non-qcow2 sources, since raw disks have no backing-file
// support).
func writeCloneDisk(srcPath, dstPath, format string, linked bool) error {
	if !filepath.IsAbs(srcPath) || strings.Contains(srcPath, "..") {
		return fmt.Errorf("clone source must be an absolute disk path without traversal")
	}
	ctx, cancel := diskWork(srcPath, filepath.Dir(dstPath))
	defer cancel()

	if linked && format == "qcow2" {
		if out, err := sysutil.DefaultRunner.Run(ctx, "qemu-img", "create",
			"-f", "qcow2", "-F", "qcow2", "-b", srcPath, dstPath); err != nil {
			return fmt.Errorf("qemu-img create (linked): %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	}

	if out, err := sysutil.DefaultRunner.Run(ctx, "qemu-img", "convert", "-O", format, "-q", srcPath, dstPath); err != nil {
		return fmt.Errorf("qemu-img convert: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// autostartEnabledOrFalse is the best-effort autostart probe used
// inside domainToVM. libvirt's GetAutostart returns an error for
// transient states (e.g. the domain is in the middle of shutting
// off), and the rest of domainToVM already plows through the
// domain's data with the same resilience — a missing autostart
// field on a one-frame stale listing is far less disruptive than
// failing the entire VM list because one VM is mid-transition.
// Operators who care about the live value can still hit
// GET /api/vms/{id}/autostart, which uses GetDomainAutostart and
// surfaces the error verbatim.
func autostartEnabledOrFalse(dom *libvirt.Domain) bool {
	enabled, err := dom.GetAutostart()
	if err != nil {
		return false
	}
	return enabled
}

// ExportBackupOptions controls the existing WebKVM backup format
// (tar with domain.xml + disk files). The legacy on-disk format is
// preserved when Compress is "gzip"; new exports default to zstd for
// better ratio and faster throughput.
type ExportBackupOptions struct {
	Compress    string // "gzip" (legacy) or "zstd" (default for new exports)
	ZstdLevel   int    // 1..22, default 19
	RepackDisks bool   // if true, compress qcow2 disks; keep raw disks unchanged
}

// ExportDomain streams a backup of the domain (XML + disk files) to w.
// By default it uses zstd compression (much faster + better ratio than
// gzip); pass opts.Compress="gzip" for backward compatibility with
// archives produced by older versions of WebKVM.
//
// The output is a tar containing domain.xml, disks/, and manifest.txt.
// When opts.RepackDisks is true, the producer compresses and flattens
// qcow2 disks into standalone images. Raw disks retain their original format.
//
// Export and scheduled backup share the archive producer.
// The VM must be shut off before exporting.
func (c *Connector) ExportDomain(ctx context.Context, id string, opts ExportBackupOptions, w io.Writer) (backupstore.ProducerResult, error) {
	if err := c.ensureConnected(); err != nil {
		return backupstore.ProducerResult{}, err
	}
	dom, err := c.lookupDomain(id)
	if err != nil {
		return backupstore.ProducerResult{}, err
	}
	defer dom.Free()
	release, err := c.shareDisksBriefly(ctx, id)
	if err != nil {
		return backupstore.ProducerResult{}, err
	}
	defer release()

	var xmlFlags libvirt.DomainXMLFlags
	if opts.RepackDisks {
		state, _, err := dom.GetState()
		if err != nil {
			return backupstore.ProducerResult{}, fmt.Errorf("get VM state: %w", err)
		}
		if state != libvirt.DOMAIN_SHUTOFF {
			return backupstore.ProducerResult{}, errors.New("VM must be shut off before repacking disks")
		}
		// Use the configured disk graph, not backing paths discovered by a
		// running QEMU process.
		xmlFlags = libvirt.DOMAIN_XML_INACTIVE
	}
	xmlDesc, err := dom.GetXMLDesc(xmlFlags)
	if err != nil {
		return backupstore.ProducerResult{}, fmt.Errorf("get xml: %w", err)
	}

	if err := c.validateDisksReadable(xmlDesc); err != nil {
		return backupstore.ProducerResult{}, err
	}

	disks := c.parseDisksFiltered(xmlDesc, true)
	vmBackup := backupstore.VMBackup{
		ID:        id,
		DomainXML: xmlDesc,
		Disks:     disks,
		Staged:    map[string]string{},
	}
	// The archive has only the active images: one that depends on others, such
	// as the disk of a cloud image or one with snapshots, goes in merged.
	chains, err := c.diskChains(dom, xmlDesc)
	if err != nil {
		return backupstore.ProducerResult{}, err
	}
	defer func() {
		for _, p := range vmBackup.Staged {
			if err := netfile.Remove(p); err != nil {
				slog.Warn("export_staging_not_removed", "path", p, "err", err)
			}
		}
	}()
	uuid, err := dom.GetUUIDString()
	if err != nil {
		return backupstore.ProducerResult{}, err
	}
	// Nothing stops the VM from starting now.
	changed := backupstore.WatchDisks(chainImages(chains))
	for _, d := range chains {
		if len(d.layers) < 2 {
			continue
		}
		active := d.layers[0]
		p, err := libvirtbackup.NewLive(sysutil.DefaultRunner).Flatten(ctx, uuid, active.path, active.format, filepath.Dir(active.path), "", opts.RepackDisks)
		if err != nil {
			return backupstore.ProducerResult{}, err
		}
		vmBackup.Staged[active.path] = p
	}
	producerOpts := backupstore.ProducerOpts{
		Compression:   opts.Compress,
		ZstdLevel:     opts.ZstdLevel,
		RepackDisks:   opts.RepackDisks,
		DiskSizeLimit: 0, // export has no size cap (the request body can be huge)
	}
	res, err := backupstore.ProduceVMArchive(ctx, vmBackup, producerOpts, w)
	if err == nil {
		err = changed()
	}
	return res, err
}

// resolveUniqueDomainName returns name if no existing domain has it, or
// "<name>-N" (incrementing N from 1) until a free name is found. Used by
// the import paths so a re-imported VM never collides with the original.
func (c *Connector) resolveUniqueDomainName(name string) (string, error) {
	if !nameRE.MatchString(name) {
		return "", fmt.Errorf("invalid domain name %q", name)
	}
	if err := c.ensureConnected(); err != nil {
		return "", err
	}
	// Every successful lookup returns a virDomainPtr that holds a
	// reference in libvirtd until it is freed. Discarding it with `_`
	// leaked one object per probe — and this loop probes up to 1000
	// times, so importing repeatedly into a namespace with many
	// same-prefixed VMs grew the backend's RSS and libvirtd's
	// reference table without bound.
	taken := func(n string) bool {
		dom, err := c.conn.LookupDomainByName(n)
		if err != nil {
			return false
		}
		dom.Free()
		return true
	}
	if !taken(name) {
		// Not found: original is fine.
		return name, nil
	}
	for i := 1; i < 1000; i++ {
		candidate := fmt.Sprintf("%s-%d", name, i)
		if !taken(candidate) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("could not find a free name after 1000 attempts starting at %s", name)
}

// DomainExists reports whether a domain with exactly this name is already
// defined, regardless of power state. Same lookup semantics as
// resolveUniqueDomainName: a failed LookupDomainByName means the name is
// free. Used by the appliance deploy pre-flight so a deployment is
// rejected BEFORE any image I/O can overwrite an existing disk.
func (c *Connector) DomainExists(name string) (bool, error) {
	if err := c.ensureConnected(); err != nil {
		return false, err
	}
	if name == "" {
		return false, fmt.Errorf("empty name")
	}
	dom, err := c.conn.LookupDomainByName(name)
	if err == nil {
		// Free the reference: the caller only wants the boolean, and
		// leaking a virDomainPtr per call kept the domain object (and
		// its XML) pinned in libvirtd for the life of the backend.
		dom.Free()
		return true, nil
	}
	return false, nil
}

// normalizeMachineType rewrites versioned machine attributes (e.g.
// "pc-q35-10.2", "pc-i440fx-7.1") to the short canonical form
// ("q35", "pc") so libvirt resolves them to whatever the destination
// qemu actually supports. Without this, a VM exported from a host with
// a newer qemu (e.g. 10.2.x) will fail to import on a host with an
// older qemu (e.g. 10.0.x) because the destination qemu does not know
// the versioned machine type. Idempotent: re-applying it is a no-op.
//
// Handles both single-quoted ('machine=...') and double-quoted
// ("machine=...") attribute syntax, and both major chipsets.
//
// Some distributions name the versions their own way: pc-q35-noble in Ubuntu,
// pc-q35-rhel9.6.0 in the family of Red Hat.
func normalizeMachineType(xmlStr string) string {
	return machineTypeRe.ReplaceAllStringFunc(xmlStr, func(m string) string {
		chipset := "pc"
		if strings.Contains(m, "q35") {
			chipset = "q35"
		}
		quote := m[len(m)-1:]
		return "machine=" + quote + chipset + quote
	})
}

var machineTypeRe = regexp.MustCompile(`\bmachine=(?:'(?:pc-(?:q35|i440fx)-[^']+|ubuntu(?:-q35)?)'|"(?:pc-(?:q35|i440fx)-[^"]+|ubuntu(?:-q35)?)")`)

// ImportDomain restores a VM from a WebKVM backup produced by ExportDomain.
// The archive may be gzip (.tar.gz) or zstd (.tar.zst) compressed, or a
// plain tar. Disk files from the archive are placed into the requested
// pool (or "default").
//
// Returns the new VM's uuid, resolved name, and a list of non-fatal
// warnings (e.g. CDROM source files that do not exist on the
// destination — the VM can be defined but will fail to start until
// the user uploads the missing ISO). An empty warning slice means a
// clean import.
// ImportOpts carries optional overrides applied while importing a
// VM from a backup archive (or OVA). Zero values mean "keep whatever
// is inside the archive" — the behaviour before these options
// existed. Autostart is a pointer so callers can distinguish
// "don't touch" (nil) from "explicitly set false" (*false).
type ImportOpts struct {
	// Network rewrites every <source network='...'> on the VM's
	// interfaces. Empty string keeps the archive's network.
	Network string
	// VCPUs overrides the <vcpu> element. 0 keeps the archive's.
	VCPUs int
	// RAMMB overrides <memory> (KiB in the XML). 0 keeps it.
	RAMMB int
	// Autostart sets libvirt's domain autostart flag after the
	// VM is defined. nil leaves the libvirt default untouched.
	Autostart *bool
	// SourceSize is the compressed archive size in bytes. Used as
	// the denominator when reporting disk-copy progress.
	SourceSize int64
	// Admin is true when the caller is an administrator. Only then are the
	// RBAC-relevant metadata fields (tags, groups) of the archive carried over.
	Admin bool
	// Owner is the user the caller will assign the new VM to. The snapshots
	// record it: reverting to one must not change who the VM belongs to.
	Owner string
	// OnProgress is invoked with a 0-100 percentage, a stable stage
	// code (restore_copying, restore_define, done...) and its
	// interpolation vars as the import progresses. Optional.
	OnProgress func(pct int, stage string, vars map[string]any)
	// OnArtifacts receives the files created by a successful KVM import and
	// a cleanup function to call only after deleting the imported domain.
	OnArtifacts func(pool string, names []string, cleanup func() error)
}

func (o ImportOpts) report(pct int, stage string, vars map[string]any) {
	if o.OnProgress != nil {
		o.OnProgress(pct, stage, vars)
	}
}

// countingReader wraps an io.Reader and reports the cumulative
// percentage of bytes read against a known total. Used to give the
// UI a live bar while the (multi-GB) disk bodies stream out of the
// archive into the pool. Reporting is rate-limited to whole
// percentage points so UpdateJob isn't hammered thousands of times.
type countingReader struct {
	r     io.Reader
	total int64
	seen  int64
	base  int
	span  int
	last  int
	on    func(pct int)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.seen += int64(n)
	if c.total > 0 {
		pct := c.base + int(float64(c.seen)/float64(c.total)*float64(c.span))
		if pct > c.base+c.span {
			pct = c.base + c.span
		}
		if pct > c.last {
			c.last = pct
			c.on(pct)
		}
	}
	return n, err
}

func (c *Connector) ImportDomain(tarPath, newName, poolName string, opts ImportOpts) (string, string, []string, error) {
	if err := c.ensureConnected(); err != nil {
		return "", "", nil, err
	}
	if poolName == "" {
		poolName = c.DiskPoolName()
	}
	poolPath, err := c.GetPoolPath(poolName)
	if err != nil {
		return "", "", nil, fmt.Errorf("get pool path: %w", err)
	}

	// Auto-detect gzip/zstd/plain tar. Reuse the OVA stream opener
	// — it does the same magic-byte sniffing we need here.
	raw, cleanup, err := openOVAStream(tarPath)
	if err != nil {
		return "", "", nil, err
	}
	defer cleanup()
	tr := tar.NewReader(raw)

	var xmlBytes, nvram []byte
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", nil, err
		}
		if hdr.FileInfo().IsDir() {
			continue
		}
		// We only need domain.xml from the first pass. Disk bodies are
		// streamed straight to the pool in a second pass; loading them
		// into a []byte would OOM the process on multi-GB imports.
		if hdr.Name == "domain.xml" {
			xmlBytes, err = readAllLimited(tr, maxDomainXMLBytes)
			if err != nil {
				return "", "", nil, err
			}
		}
		if hdr.Name == backupstore.NVRAMEntry {
			if nvram, err = readAllLimited(tr, backupstore.MaxNVRAMBytes); err != nil {
				return "", "", nil, err
			}
		}
	}
	if len(xmlBytes) == 0 {
		return "", "", nil, badInput("this file is not a copy of a VM: it has no domain.xml")
	}
	opts.report(5, "restore_copying", nil)

	xmlStr := clearImportedDomainIdentity(string(xmlBytes))

	// Determine the effective name: caller-supplied, else <name> in the archive.
	effectiveName := newName
	if effectiveName == "" {
		if m := regexp.MustCompile(`<name>([^<]*)</name>`).FindStringSubmatch(xmlStr); len(m) > 1 {
			effectiveName = m[1]
		}
	}
	if effectiveName == "" {
		return "", "", nil, fmt.Errorf("archive missing domain name")
	}
	// The name may come from the uploaded archive's <name> element, not
	// just from the (already validated) caller-supplied newName. It is
	// later used in filesystem paths (the NVRAM "/<name>_VARS.fd"
	// rewrite below), so reject anything that could escape the pool
	// directory or inject XML before it is used.
	if !nameRE.MatchString(effectiveName) {
		return "", "", nil, fmt.Errorf("invalid domain name in archive %q (allowed: A-Z a-z 0-9 . _ -, max 63 chars)", effectiveName)
	}
	resolvedName, err := c.resolveUniqueDomainName(effectiveName)
	if err != nil {
		return "", "", nil, err
	}
	// resolveUniqueDomainName may append "-N"; re-validate the final value
	// so nothing that skips nameRE (e.g. a caller-supplied name) reaches
	// the NVRAM path rewrite.
	if !nameRE.MatchString(resolvedName) {
		return "", "", nil, fmt.Errorf("invalid resolved domain name %q", resolvedName)
	}
	// Always rewrite the <name> in the XML to the resolved value (handles
	// both caller-supplied and archive-supplied names, and the rename case).
	// xmlEscape guards against a caller- or archive-supplied name breaking
	// out of the <name> element (XML/QEMU-arg injection).
	re := regexp.MustCompile(`<name>[^<]*</name>`)
	if loc := re.FindStringIndex(xmlStr); loc != nil {
		xmlStr = xmlStr[:loc[0]] + "<name>" + xmlEscape(resolvedName) + "</name>" + xmlStr[loc[1]:]
	}
	// Also update the title if present.
	titleRe := regexp.MustCompile(`<title>[^<]*</title>`)
	if loc := titleRe.FindStringIndex(xmlStr); loc != nil {
		xmlStr = xmlStr[:loc[0]] + "<title>" + xmlEscape(resolvedName) + "</title>" + xmlStr[loc[1]:]
	}
	xmlStr = firmwareOfHost(xmlStr, fileExists)

	// Normalize the machine type to the short canonical form so libvirt
	// resolves it to whatever the destination's qemu actually supports.
	// The exporter may have been a host with a newer qemu (e.g. pc-q35-10.2
	// on a 10.2.x build) and the importer's qemu (e.g. 10.0.x) does not
	// know that version. "q35" / "pc" are the short forms that libvirt
	// always resolves to the latest available machine type for the chipset.
	xmlStr = normalizeMachineType(xmlStr)

	// Optional overrides: rewiring the NICs to a different network
	// and/or overriding the vCPU / RAM allocation. Each is a no-op
	// when the caller leaves the corresponding field zeroed.
	if opts.Network != "" {
		xmlStr = rewriteImportNetwork(xmlStr, opts.Network, c.bridgeExists(opts.Network))
	}
	if opts.VCPUs > 0 {
		xmlStr = regexp.MustCompile(`<vcpu[^>]*>[\s\S]*?</vcpu>`).
			ReplaceAllString(xmlStr, fmt.Sprintf("<vcpu placement='static'>%d</vcpu>", opts.VCPUs))
	}
	if opts.RAMMB > 0 {
		xmlStr = regexp.MustCompile(`<memory[^>]*>[\s\S]*?</memory>`).
			ReplaceAllString(xmlStr, fmt.Sprintf("<memory unit='KiB'>%d</memory>", opts.RAMMB*1024))
	}

	// Build the set of disk basenames the XML actually references, so
	// the second pass only writes disks that will be used (avoids
	// orphan files in the pool when an archive carries extras).
	diskRe := regexp.MustCompile(`<source\s+file=(["'])([^"']+)(["'])([^/>]*)/>`)
	referenced := map[string]bool{}
	for _, m := range diskRe.FindAllStringSubmatch(xmlStr, -1) {
		if len(m) >= 3 {
			referenced[filepath.Base(m[2])] = true
		}
	}

	// Second pass: re-open the archive and stream every referenced disk
	// straight from the tar body to its destination in the pool. This
	// avoids the multi-GB []byte allocation that used to OOM-kill the
	// backend on large imports.
	raw2, cleanup2, err := openOVAStream(tarPath)
	if err != nil {
		return "", "", nil, err
	}
	defer cleanup2()
	// Wrap the stream so the UI gets a live percentage while the
	// disk bodies stream into the pool. total = compressed size.
	if opts.SourceSize > 0 && opts.OnProgress != nil {
		raw2 = &countingReader{
			r:     raw2,
			total: opts.SourceSize,
			base:  5,
			span:  85,
			on: func(pct int) {
				opts.report(pct, "restore_copying", nil)
			},
		}
	}
	tr2 := tar.NewReader(raw2)
	diskWritten := map[string]string{} // arcName -> dst path
	extractionComplete := false
	defer func() {
		if !extractionComplete {
			removeImportedDisks(diskWritten)
		}
	}()
	var artifacts importedFiles
	var firstDiskPath string

	// The destination basename is the new VM name, with a
	// counter suffix on collision. The first disk lands as
	// "<newName>.qcow2"; subsequent disks (or re-imports) land
	// as "<newName>-2.qcow2", "<newName>-3.qcow2", etc.
	// The arcName is preserved in diskWritten so the post-loop
	// XML rewrite can map each <source file='...'> reference
	// to its new on-disk path.
	diskCounter := 0
	var activePath string // actual destination of the first imported disk
	budget := newDiskBudget(poolPath)

	for {
		hdr, err := tr2.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", nil, err
		}
		if hdr.FileInfo().IsDir() {
			continue
		}
		if !strings.HasPrefix(hdr.Name, "disks/") {
			continue
		}
		base := filepath.Base(hdr.Name)
		if !referenced[base] {
			// Skip disk bodies not referenced by the XML.
			continue
		}
		var dst string
		var derr error
		// Use resolvedName (not newName) so the disk file
		// matches the actual VM name libvirt will register.
		// If the caller asked for "myvm" and a "myvm"
		// already exists, resolveUniqueDomainName returns
		// "myvm-1"; the disk should also be "myvm-1.qcow2"
		// to keep the VM and its disk in sync.
		if diskCounter == 0 {
			dst, derr = VMDiskPath(poolPath, resolvedName, ".qcow2")
		} else {
			// Subsequent disks of the same VM: use a counter
			// suffix derived from the import order. The
			// collision counter is global within this import
			// (it doesn't re-scan the pool between disks), so
			// the second disk becomes "<resolvedName>-2.qcow2",
			// the third "-3", etc.
			probe := fmt.Sprintf("%s-%d", resolvedName, diskCounter+1)
			dst, derr = VMDiskPath(poolPath, probe, ".qcow2")
		}
		if derr != nil {
			return "", "", nil, fmt.Errorf("resolve disk path: %w", derr)
		}
		if !strings.HasPrefix(filepath.Clean(dst), filepath.Clean(poolPath)+string(os.PathSeparator)) {
			return "", "", nil, fmt.Errorf("invalid disk path %q", dst)
		}
		if err := budget.take(hdr.Size); err != nil {
			return "", "", nil, err
		}
		if err := writeArchiveBody(tr2, dst, hdr.Size); err != nil {
			return "", "", nil, fmt.Errorf("extract disk %s: %w", dst, err)
		}
		if diskCounter == 0 {
			activePath = dst
		}
		artifacts.record(dst)
		if firstDiskPath == "" {
			firstDiskPath = dst
		}
		diskWritten[hdr.Name] = dst
		diskCounter++
	}
	// Re-register the new files with libvirt. We wrote them directly
	// to the pool directory (to avoid a multi-GB []byte allocation),
	// which bypasses the volume registry. Without a refresh, the
	// files are "ghost" disks — visible on disk, referenced by the
	// domain XML, but invisible to `virsh vol-list` and to
	// /api/storage/volumes. One refresh at the end of the write
	// loop picks up every disk we just wrote; subsequent calls
	// within the same import would be no-ops.
	if len(diskWritten) > 0 {
		if pool, err := c.pool(poolName); err == nil {
			if rerr := c.refresh(pool); rerr != nil {
				// Not fatal: the domain definition below will
				// still succeed (libvirt does not require a
				// volume entry to use a file in a dir pool).
				// Log so the operator can manually refresh
				// if the vol listing stays empty.
				slog.Warn("import_pool_refresh_failed",
					"pool", poolName, "err", rerr.Error())
			}
			pool.Free()
		} else {
			slog.Warn("import_pool_lookup_failed",
				"pool", poolName, "err", err.Error())
		}
	}

	xmlStr = diskRe.ReplaceAllStringFunc(xmlStr, func(match string) string {
		sm := diskRe.FindStringSubmatch(match)
		if len(sm) < 5 {
			return match
		}
		base := filepath.Base(sm[2])
		dst, ok := diskWritten["disks/"+base]
		if !ok {
			return match
		}
		return "<source file=" + sm[1] + dst + sm[3] + sm[4] + "/>"
	})

	// Strip every <disk type='file' device='cdrom'>...</disk>
	// block from the XML before defining the domain. The exporter
	// captured the CDROM source path verbatim, but that path is
	// almost certainly wrong on the destination host (different
	// pool, different basename because of upload-time dedup, or
	// the user simply never re-uploaded the ISO). Leaving it in
	// would make the import succeed but the VM refuse to start
	// with a hard-to-diagnose "Cannot access storage file" error.
	//
	// Stripping is a stronger guarantee than warning: the VM is
	// always startable after a clean import, and the user can
	// attach any ISO via the Storage page + Add Disk dialog.
	// We match the full <disk ...>...</disk> block (with `(?s)`
	// so the dot matches newlines) and only when the device
	// attribute is 'cdrom' — disk devices and any other device
	// types are left alone.
	cdromBlockRe := regexp.MustCompile(`(?s)<disk\s+type='file'\s+device='cdrom'\s*>\s*.*?</disk>`)
	stripped := cdromBlockRe.FindAllString(xmlStr, -1)
	xmlStr = cdromBlockRe.ReplaceAllString(xmlStr, "")

	var warnings []string
	if len(stripped) > 0 {
		// Build a short, single warning that lists the paths we
		// dropped, so the operator knows what they need to
		// re-attach if they want boot-from-ISO to work.
		pathRe := regexp.MustCompile(`<source\s+file='([^']+)'`)
		var paths []string
		for _, blk := range stripped {
			if m := pathRe.FindStringSubmatch(blk); len(m) >= 2 {
				paths = append(paths, filepath.Base(m[1]))
			}
		}
		switch {
		case len(paths) == 1:
			warnings = append(warnings, fmt.Sprintf("CDROM device was discarded on import (source: %s). Attach an ISO via the Storage page → Add Disk if you want boot-from-ISO.", paths[0]))
		default:
			warnings = append(warnings, fmt.Sprintf("%d CDROM devices were discarded on import (%s). Attach ISOs via the Storage page → Add Disk if you want boot-from-ISO.", len(paths), strings.Join(paths, ", ")))
		}
	}

	opts.report(90, "restore_define", nil)
	// The XML comes from the archive: it is untrusted for EVERY role. It is
	// validated, re-serialised and only disks extracted above may be
	// referenced (audit #2).
	allowedDisks := make(map[string]bool, len(diskWritten))
	for _, dst := range diskWritten {
		allowedDisks[dst] = true
	}
	c.freeNVRAM(resolvedName)
	dom, err := c.defineDomain(xmlStr, DomainPolicy{AllowedDiskFiles: allowedDisks})
	if err != nil {
		// Do not leave extracted disks behind for a definition we refused.
		for _, dst := range diskWritten {
			_ = netfile.Remove(dst)
		}
		return "", "", nil, fmt.Errorf("define domain: %w", err)
	}
	extractionComplete = true
	defer dom.Free()
	uuid, err := dom.GetUUIDString()
	if err != nil {
		return "", "", nil, err
	}

	if nvram != nil {
		if err := restoreNVRAM(dom, nvram); err != nil {
			warnings = append(warnings, fmt.Sprintf("The UEFI variables of the VM were not restored: %v. If it does not start its system, choose the disk in the firmware menu.", err))
		}
	}
	if strings.Contains(xmlStr, "<tpm") {
		warnings = append(warnings, "The TPM of the VM starts empty, because a backup does not have its keys. A disk encrypted with BitLocker asks for its recovery key.")
	}

	// The sanitiser dropped <metadata>; carry over only the descriptive
	// fields (alias, notes...). Ownership and template/shared flags are never
	// taken from an archive. Best effort.
	if meta, ok := archiveMeta(xmlBytes, opts.Admin); ok {
		if merr := c.SetVMMeta(uuid, meta); merr != nil {
			slog.Warn("import_meta_restore_failed", "uuid", uuid, "err", merr)
		}
	}

	// Optional autostart override. The VM is already defined, so a
	// failure here is non-fatal — log it but keep the import result.
	if opts.Autostart != nil {
		if err := dom.SetAutostart(*opts.Autostart); err != nil {
			slog.Warn("import_autostart_failed",
				"uuid", uuid, "autostart", *opts.Autostart, "err", err.Error())
		}
	}

	// Third pass: restore snapshot metadata and overlay volumes from
	// the archive. This is best-effort — failures produce a warning
	// but do not abort the import (the VM is already defined and the
	// active disk is usable without the snapshot history).
	opts.report(95, "restore_define", nil)
	warnings = append(warnings, c.restoreSnapshots(tarPath, resolvedName, poolPath, activePath, opts.Owner, dom, &artifacts)...)
	_ = c.RefreshPool(poolName) // libvirt does not know the new layers yet
	// Gate C (audit #6): the extracted disks, and the snapshot chain just
	// rebuilt behind them, must not reference files outside the pool
	// (qcow2 backing file / data-file pointing at host files).
	if cerr := verifyImportedDisks(dom, poolPath, diskWritten, artifacts); cerr != nil {
		_ = dom.UndefineFlags(libvirt.DOMAIN_UNDEFINE_SNAPSHOTS_METADATA | libvirt.DOMAIN_UNDEFINE_NVRAM)
		if cleanupErr := artifacts.cleanup(); cleanupErr != nil {
			cerr = errors.Join(cerr, cleanupErr)
		}
		_ = c.RefreshPool(poolName)
		return "", "", nil, fmt.Errorf("imported disk rejected: %w", cerr)
	}
	artifacts.report(c, poolName, opts.OnArtifacts)
	opts.report(100, "done", nil)

	return uuid, resolvedName, warnings, nil
}

// rewriteImportNetwork points every NIC in imported XML at the selected
// network. WebKVM networks are Linux bridges (<source bridge='...'>), while
// older archives may reference a libvirt network (<source network='...'>);
// the interface type and source element must agree.
func rewriteImportNetwork(xmlStr, network string, bridge bool) string {
	if network == "" {
		return xmlStr
	}
	netType := "network"
	srcTag := "<source network='" + xmlEscape(network) + "'/>"
	if bridge {
		netType = "bridge"
		srcTag = "<source bridge='" + xmlEscape(network) + "'/>"
	}
	typeRe := regexp.MustCompile(`(\btype=['"])[^'"]*(['"])`)
	// A macvtap NIC uses dev and mode instead of network or bridge.
	// Replace the entire source, including mode and any old port ID.
	srcRe := regexp.MustCompile(`<source\b[^>]*\s(?:network|bridge|dev)\s*=\s*['"][^'"]*['"][^>]*/>`)
	ifaceRe := regexp.MustCompile(`(?s)<interface\b[^>]*>.*?</interface>`)
	return ifaceRe.ReplaceAllStringFunc(xmlStr, func(block string) string {
		openEnd := strings.Index(block, ">")
		if openEnd < 0 {
			return block
		}
		open := block[:openEnd]
		if typeRe.MatchString(open) {
			open = typeRe.ReplaceAllString(open, "${1}"+netType+"${2}")
		} else {
			open += " type='" + netType + "'"
		}
		return open + srcRe.ReplaceAllLiteralString(block[openEnd:], srcTag)
	})
}

// clearImportedDomainIdentity removes the original UUID, NVRAM path and MACs.
// MACs are cleared even when the import uses the original name.
func clearImportedDomainIdentity(xml string) string {
	xml = regexp.MustCompile(`(?s)<uuid>[^<]*</uuid>\n?`).ReplaceAllString(xml, "")
	xml = withoutNVRAMFile(xml)
	return regexp.MustCompile(`<mac(?:\s[^>]*?)?(?:/>|>\s*</mac>)`).ReplaceAllString(xml, "")
}

// verifyImportedDisks checks every disk this import wrote: qcow2 images must
// have a backing chain that stays inside poolPath and no external data-file;
// other formats are inspected for extents pointing outside the image.
func verifyImportedDisks(dom *libvirt.Domain, poolPath string, written map[string]string, artifacts importedFiles) error {
	if len(written) == 0 || !imgsafe.Available() {
		return nil
	}
	xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		return fmt.Errorf("read back definition: %w", err)
	}
	root, err := parseStrict([]byte(xmlDesc))
	if err != nil {
		// libvirt's own output may carry namespaced metadata; fall back to
		// checking every written file as qcow2-or-probed.
		root = nil
	}
	formats := map[string]string{}
	if root != nil {
		if devs := root.child("devices"); devs != nil {
			for _, d := range devs.Kids {
				if d.Name != "disk" {
					continue
				}
				src, drv := d.child("source"), d.child("driver")
				if src == nil || drv == nil {
					continue
				}
				f, _ := src.attr("file")
				formats[f] = mustAttr(drv, "type")
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	for _, dst := range written {
		switch f := formats[dst]; f {
		case "raw":
			continue
		case "", "qcow2":
			if err := imgsafe.CheckChainInside(ctx, dst, f, poolPath, artifacts.paths()); err != nil {
				return fmt.Errorf("%s: %w", filepath.Base(dst), err)
			}
		default:
			if _, err := imgsafe.Inspect(ctx, dst, f); err != nil {
				return fmt.Errorf("%s: %w", filepath.Base(dst), err)
			}
		}
	}
	return nil
}

func removeImportedDisks(disks map[string]string) {
	for _, path := range disks {
		_ = netfile.Remove(path)
	}
}

// writeArchiveBody streams an archive entry (r) straight to path
// without buffering it in memory. Snapshot overlays / base disks can
// be gigabytes; io.ReadAll on them would OOM the backend.
func writeArchiveBody(r io.Reader, path string, max int64) error {
	// A pool may contain unrelated volumes or symlinks, and a path
	// selected by VMDiskPath is only a candidate until this open.
	cleaned := filepath.Clean(path)
	if !filepath.IsAbs(cleaned) || strings.Contains(cleaned, "..") {
		return fmt.Errorf("invalid archive path %q", path)
	}
	f, err := fsutil.CreateExclusive(filepath.Dir(cleaned), filepath.Base(cleaned), 0644)
	if err != nil {
		return err
	}
	if err := saveLimited(f, r, max); err != nil {
		_ = netfile.Remove(path)
		return err
	}
	return nil
}

// importedFiles records the exact files created in the selected pool,
// including snapshot layers that are absent from the active domain XML.
type importedFiles []struct {
	path string
	info os.FileInfo
}

func (files *importedFiles) record(path string) {
	if files == nil {
		return
	}
	info, _ := os.Lstat(path)
	*files = append(*files, struct {
		path string
		info os.FileInfo
	}{path, info})
}

func (files importedFiles) paths() []string {
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.path
	}
	return paths
}

func (files importedFiles) report(c *Connector, pool string, onArtifacts func(string, []string, func() error)) {
	if onArtifacts == nil {
		return
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, filepath.Base(f.path))
	}
	onArtifacts(pool, names, func() error {
		if len(files) == 0 {
			return nil
		}
		if err := c.ensureConnected(); err != nil {
			return err
		}
		sources, err := c.diskSourcesInUse()
		if err != nil {
			return err
		}
		for i, f := range files {
			if sources.contains(models.StorageVolume{Pool: pool, Name: names[i], Path: f.path}) {
				return fmt.Errorf("imported disk %q is still in use", f.path)
			}
		}
		cleanupErr := files.cleanup()
		if err := c.RefreshPool(pool); err != nil {
			slog.Warn("import_rollback_pool_refresh_failed", "pool", pool, "err", err)
		}
		return cleanupErr
	})
}

func (files importedFiles) cleanup() error {
	var errs []error
	for _, f := range files {
		current, err := os.Lstat(f.path)
		switch {
		case os.IsNotExist(err):
			continue
		case err == nil && (f.info == nil || !current.Mode().IsRegular() || !os.SameFile(current, f.info)):
			err = fmt.Errorf("imported file identity changed")
		case err == nil:
			err = netfile.Remove(f.path)
		}
		if err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("remove imported disk %q: %w", f.path, err))
		}
	}
	return errors.Join(errs...)
}

// restoreSnapshots reads snapshot entries from a backup archive,
// copies overlay volumes to the pool, fixes the qcow2 backing chain,
// and recreates each snapshot via DomainSnapshotCreateXML with the
// REDEFINE flag. Returns what could not be restored, if anything.
func (c *Connector) restoreSnapshots(tarPath, resolvedName, poolPath, activePath, owner string, dom *libvirt.Domain, artifacts *importedFiles) []string {
	raw3, cleanup3, err := openOVAStream(tarPath)
	if err != nil {
		return []string{fmt.Sprintf("restore snapshots: open archive: %v", err)}
	}
	defer cleanup3()

	tr3 := tar.NewReader(raw3)
	snapBudget := newDiskBudget(poolPath)
	var allocated []string
	keepVolumes := false
	defer func() {
		if !keepVolumes {
			for _, path := range allocated {
				_ = netfile.Remove(path)
			}
		}
	}()
	// Export locates snapshot volumes by these filenames. Reserve each
	// name exclusively and stop snapshot restoration if it is occupied.
	writeVolume := func(suffix string, size int64) (string, error) {
		path := filepath.Join(poolPath, resolvedName+suffix)
		if !filepath.IsAbs(path) || strings.Contains(path, "..") {
			return "", fmt.Errorf("invalid archive path %q", path)
		}
		if err := snapBudget.take(size); err != nil {
			return "", err
		}
		if err := writeArchiveBody(tr3, path, size); err != nil {
			if errors.Is(err, os.ErrExist) {
				return "", fmt.Errorf("%s: %w", path, err)
			}
			return "", err
		}
		allocated = append(allocated, path)
		return path, nil
	}

	// Collect snapshot data from the archive.
	type snapRestore struct {
		xmlBytes   []byte
		volumePath string
		arcName    string // file name the overlay had when archived
	}
	snapshots := map[string]*snapRestore{} // snapName → restore data
	var basePath, baseName string
	var restoreOrder []string // snapshot names in archive order

	for {
		hdr, err := tr3.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return []string{fmt.Sprintf("restore snapshots: read tar: %v", err)}
		}
		if hdr.FileInfo().IsDir() {
			continue
		}
		if !strings.HasPrefix(hdr.Name, "snapshots/") || hdr.Name == "snapshots/" {
			continue
		}
		rest := strings.TrimPrefix(hdr.Name, "snapshots/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) < 1 || parts[0] == "" {
			continue
		}
		snapName := parts[0]
		if snapName != "_base" && !nameRE.MatchString(strings.TrimSuffix(snapName, ".xml")) {
			continue // never let an archive path component shape a pool filename
		}

		if snapName == "_base" {
			// Root base disk of the backing chain.
			if len(parts) == 2 {
				if basePath != "" {
					return []string{"restore snapshots: duplicate _base volume"}
				}
				var werr error
				basePath, werr = writeVolume(".base", hdr.Size)
				if werr != nil {
					if errors.Is(werr, os.ErrExist) {
						return []string{fmt.Sprintf("restore snapshots: %v; existing volume preserved", werr)}
					}
					return []string{fmt.Sprintf("restore snapshots: write _base: %v", werr)}
				}
				baseName = parts[1]
				artifacts.record(basePath)
			}
			continue
		}

		if len(parts) == 1 && strings.HasSuffix(parts[0], ".xml") {
			// Snapshot metadata XML.
			body, rerr := readAllLimited(tr3, maxDomainXMLBytes)
			if rerr != nil {
				return []string{fmt.Sprintf("restore snapshots: read %s: %v", hdr.Name, rerr)}
			}
			name := strings.TrimSuffix(snapName, ".xml")
			if _, ok := snapshots[name]; !ok {
				snapshots[name] = &snapRestore{}
				restoreOrder = append(restoreOrder, name)
			}
			snapshots[name].xmlBytes = body
		} else if len(parts) == 2 {
			// Snapshot overlay volume. Stream it straight to the
			// pool — io.ReadAll here OOMs the backend on VMs with
			// multi-GB snapshots (the overlay bodies are GBs).
			if _, ok := snapshots[snapName]; !ok {
				snapshots[snapName] = &snapRestore{}
				restoreOrder = append(restoreOrder, snapName)
			}
			sr := snapshots[snapName]
			if sr.volumePath != "" {
				return []string{fmt.Sprintf("restore snapshots: duplicate %s volume", snapName)}
			}
			var werr error
			sr.volumePath, werr = writeVolume("."+snapName, hdr.Size)
			if werr != nil {
				if errors.Is(werr, os.ErrExist) {
					return []string{fmt.Sprintf("restore snapshots: %v; existing volume preserved", werr)}
				}
				return []string{fmt.Sprintf("restore snapshots: write %s: %v", snapName, werr)}
			}
			sr.arcName = parts[1]
			artifacts.record(sr.volumePath)
		}
	}

	if len(snapshots) == 0 && basePath == "" {
		return nil // no snapshot data in archive
	}

	// Fix the qcow2 backing chain. The archive chain order is:
	//   _base/<root>  ←  snap1/<overlay1>  ←  ...  ←  disks/<active>
	//
	// Each overlay's internal backing-file path points to the
	// original source, which doesn't exist on this machine. We
	// rebase each overlay to point to the correct file in the pool.
	//
	// The active disk from disks/ needs to point to the last snapshot
	// overlay (or the base if there are no overlays).
	if len(allocated) != 0 && activePath == "" {
		return []string{"restore snapshots: archive has no imported active disk"}
	}
	if _, err := exec.LookPath("qemu-img"); err != nil {
		return []string{"restore snapshots: qemu-img not found, snapshots not restored"}
	}

	// Oldest first: archives written before 0.1.24 have them in any order.
	parents := map[string]string{}
	for name, sr := range snapshots {
		parents[name] = extractSnapshotParent(string(sr.xmlBytes))
	}
	restoreOrder = parentsFirst(restoreOrder, parents)

	var warnings []string
	// Those archives may also lack a layer. Nothing can bring it back, but the
	// disk must not be passed off as complete.
	checkLayer := func(path, below string) {
		recorded, err := imgsafe.QCOW2Backing(context.Background(), path)
		if err != nil || recorded == "" || filepath.Base(recorded) == below {
			return
		}
		warnings = append(warnings, fmt.Sprintf("the archive lacks %s, a layer of the disk: the VM may not start or may miss data", filepath.Base(recorded)))
	}

	// Each overlay's backing file is the previous file in the chain.
	prevPath, prevName := basePath, baseName
	frozen := map[string]string{} // snapshot -> image it left untouched
	for _, name := range restoreOrder {
		sr := snapshots[name]
		if sr.volumePath == "" {
			continue // its overlay is the active disk, or it is inside a disk
		}
		volPath := sr.volumePath
		checkLayer(volPath, prevName)
		if prevPath != "" {
			if err := setBackingFile(volPath, prevPath); err != nil {
				return []string{fmt.Sprintf("restore snapshots: rebase %s: %v", name, err)}
			}
		} else {
			_ = setBackingFile(volPath, "")
		}
		frozen[name] = prevPath
		prevPath, prevName = volPath, sr.arcName
	}

	// From here on the active disk or snapshot metadata may reference
	// the restored volumes, even if a later operation fails.
	keepVolumes = true
	// Rebase the active disk (pool/<resolvedName>.qcow2) to point
	// to the last overlay in the chain (or the base if no overlays).
	if prevPath != "" && activePath == "" {
		return []string{"restore snapshots: archive has no active disk"}
	}
	if prevPath != "" {
		checkLayer(activePath, prevName)
		if err := setBackingFile(activePath, prevPath); err != nil {
			return []string{fmt.Sprintf("restore snapshots: rebase active disk: %v", err)}
		}
	}

	// Register the snapshots with libvirt; their data is in place already.
	var domXML string
	if len(snapshots) > 0 {
		if domXML, err = snapshotDomainXML(dom, owner); err != nil {
			return []string{fmt.Sprintf("restore snapshots: %v", err)}
		}
	}
	known := map[string]bool{}
	var lost []string
	for i, name := range restoreOrder {
		sr := snapshots[name]
		if len(sr.xmlBytes) == 0 {
			continue
		}
		overlay, source := sr.volumePath, frozen[name]
		if overlay == "" {
			overlay, source = activePath, prevPath
		}
		desc, serr := snapshotDefinition(string(sr.xmlBytes), domXML, activePath, overlay, source, known[parents[name]])
		if serr == nil {
			flags := libvirt.DOMAIN_SNAPSHOT_CREATE_REDEFINE
			if i == len(restoreOrder)-1 {
				flags |= libvirt.DOMAIN_SNAPSHOT_CREATE_CURRENT
			}
			var snap *libvirt.DomainSnapshot
			if snap, serr = dom.CreateSnapshotXML(desc, flags); serr == nil {
				snap.Free()
			}
		}
		if serr != nil {
			slog.Warn("import_snapshot_failed", "vm", resolvedName, "snapshot", name, "err", serr)
			lost = append(lost, name)
			continue
		}
		known[name] = true
	}
	if len(lost) > 0 {
		warnings = append(warnings, "snapshots not restored: "+strings.Join(lost, ", "))
	}

	return warnings
}

// parentsFirst orders names so that each comes after its parent.
func parentsFirst(names []string, parent map[string]string) []string {
	out := make([]string, 0, len(names))
	seen := map[string]bool{}
	var add func(string)
	add = func(name string) {
		if seen[name] || !slices.Contains(names, name) {
			return
		}
		seen[name] = true // before the parent: a cycle must end
		add(parent[name])
		out = append(out, name)
	}
	for _, name := range names {
		add(name)
	}
	return out
}

// snapshotDomainXML returns the definition to record in the snapshots of an
// imported VM: its own, already checked, and with its future owner.
func snapshotDomainXML(dom *libvirt.Domain, owner string) (string, error) {
	desc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE | libvirt.DOMAIN_XML_SECURE)
	if err != nil {
		return "", fmt.Errorf("domain XML: %w", err)
	}
	meta, err := getDomainVMMeta(dom)
	if err != nil {
		return "", err
	}
	meta.OwnerID = owner
	return withVMMeta(desc, meta)
}

var metadataRe = regexp.MustCompile(`(?s)<metadata>.*?</metadata>`)

func withVMMeta(domXML string, meta models.VMMeta) (string, error) {
	body, err := vmMetaXML(meta)
	if err != nil {
		return "", err
	}
	domXML = metadataRe.ReplaceAllLiteralString(domXML, "")
	return strings.Replace(domXML, "</uuid>", "</uuid><metadata>"+body+"</metadata>", 1), nil
}

// snapshotDefinition builds the XML that registers an archived snapshot. The
// archive's own XML is untrusted: it is validated, and its <domain> is replaced
// by domXML so that a revert cannot install a definition of the archive's
// choice (audit #2). source is the image that an external snapshot froze and
// overlay the one that was put on top.
func snapshotDefinition(raw, domXML, active, overlay, source string, parentKnown bool) (string, error) {
	def, err := parseSnapshotDef(raw)
	if err != nil {
		return "", err
	}
	external := 0
	for _, kind := range def.disks {
		if kind == "external" {
			external++
		}
	}
	if external > 1 || external == 1 && source == "" {
		return "", errors.New("the archive does not have its disk layers")
	}
	clean, err := SanitizeSnapshotXML(raw, overlay)
	if err != nil {
		return "", err
	}
	root, err := parseStrict([]byte(clean))
	if err != nil {
		return "", err
	}
	if !parentKnown {
		root.Kids = slices.DeleteFunc(root.Kids, func(k *xnode) bool { return k.Name == "parent" })
	}
	if external == 1 {
		was := "<source file='" + xmlEscape(active) + "'"
		if !strings.Contains(domXML, was) {
			return "", fmt.Errorf("the VM does not use %s", active)
		}
		domXML = strings.Replace(domXML, was, "<source file='"+xmlEscape(source)+"'", 1)
	}
	var sb strings.Builder
	root.serialize(&sb, 0)
	out := strings.TrimSpace(sb.String())
	return strings.TrimSuffix(out, "</domainsnapshot>") + domXML + "</domainsnapshot>", nil
}

func writeTarEntry(tw *tar.Writer, name string, data []byte, mode int64) error {
	hdr := &tar.Header{
		Name:    name,
		Mode:    mode,
		Size:    int64(len(data)),
		ModTime: time.Now(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	return nil
}

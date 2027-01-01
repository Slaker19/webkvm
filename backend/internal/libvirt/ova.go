package libvirt

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"webkvm/internal/imgsafe"
	"webkvm/internal/models"
	"webkvm/internal/netfile"
	"webkvm/internal/sysutil"

	"github.com/klauspost/compress/zstd"
)

// OVATarget identifies which hypervisor family the OVA is being generated
// for. The two families require different disk formats and different OVF
// metadata, and we don't try to bridge them with a single descriptor.
type OVATarget string

const (
	OVATargetVMware  OVATarget = "vmware"  // VirtualBox, VMware Workstation/ESXi
	OVATargetLibvirt OVATarget = "libvirt" // Proxmox, libvirt, GNOME Boxes, this app
)

// OVA compression level applied to the surrounding tar. zstd is the only
// option for OVA; gzip is kept only for legacy WebKVM backups.
type OVACompress string

const (
	OVACompressZstd OVACompress = "zstd"
)

// OVAOptions controls the writer. Sensible defaults are applied by
// ExportDomainOVA when the caller passes a zero-valued struct.
type OVAOptions struct {
	Target    OVATarget   // "vmware" (default) or "libvirt"
	Compress  OVACompress // "zstd" (default) — currently the only option
	ZstdLevel int         // 1..22, default 19
}

// diskEntry is the per-disk metadata that flows through OVF building
// and the tar writer. Declared at package scope so buildOVF can use
// it from outside ExportDomainOVA.
//
// size is the on-disk size of the converted disk (compressed VMDK
// or repacked qcow2). virtualSize is the disk's virtual size as the
// guest sees it (the value the OVF <Disk ovf:capacity> attribute
// must carry — a 30 GB virtual disk in a 5 GB streamOptimized VMDK
// has size=5GB, virtualSize=30GB).
type diskEntry struct {
	srcPath     string
	base        string
	arcPath     string
	size        int64
	virtualSize int64
}

// ExportDomainOVA streams a portable OVA archive of the domain to w. The
// resulting file is a tar containing domain.ovf, a manifest of SHA256
// checksums (domain.mf), and one disk per entry. No temporary files are
// created on disk: qemu-img writes its output to stdout and we pipe
// those bytes straight into the tar writer.
//
// For target=vmware, each disk is converted to VMDK streamOptimized
// (compressed, monolithic, single-extent — designed to be embedded in
// OVAs). For target=libvirt, each disk is re-packed to a more compact
// qcow2 via qemu-img convert -c -O qcow2 (cluster packing, no zero
// blocks). Both transformations are done by streaming; nothing is
// written to a temporary file on disk.
//
// The VM must be shut off before exporting.
func (c *Connector) ExportDomainOVA(ctx context.Context, id string, opts OVAOptions, w io.Writer) error {
	if err := c.ensureConnected(); err != nil {
		return err
	}
	dom, err := c.lookupDomain(id)
	if err != nil {
		return err
	}
	defer dom.Free()
	release, err := c.shareDisksBriefly(ctx, id)
	if err != nil {
		return err
	}
	defer release()

	xmlDesc, err := dom.GetXMLDesc(0)
	if err != nil {
		return fmt.Errorf("get xml: %w", err)
	}

	if err := c.validateDisksReadable(xmlDesc); err != nil {
		return err
	}

	disks := c.parseDisksFiltered(xmlDesc, true)
	memKB, _ := strconv.ParseInt(extractField(xmlDesc, "<memory"), 10, 64)
	vcpus := countVCPUs(xmlDesc)
	name, err := dom.GetName()
	if err != nil {
		return err
	}
	guestOS := detectOSType(name, xmlDesc)

	// OVA is a plain tar archive (per the DMTF OVF/OVA spec).
	// zstd/gzip are NOT standard for OVA: VMware/VirtualBox/Proxmox
	// expect an uncompressed tar containing the OVF, disk(s) and
	// optional manifest. The disk images themselves are already
	// compressed (streamOptimized VMDK / qcow2 with -c), so the tar
	// wrapper adds negligible size.
	tw := tar.NewWriter(w)

	var entries []diskEntry
	for _, d := range disks {
		if d.Source == "" {
			continue
		}
		if _, err := os.Stat(d.Source); err != nil {
			continue
		}
		base := filepath.Base(d.Source)
		// The tar entry must have a format extension (.vmdk for the
		// vmware target, .qcow2 for the libvirt target) so external
		// consumers like VirtualBox and Proxmox can identify the disk
		// format from the filename alone. Without the extension,
		// VBoxManage rejects the OVA with "Unsupported medium format
		// for disk image". The OVF's ovf:href is built from arcPath
		// below, so updating the path here also fixes the OVF.
		ext := ".vmdk"
		if opts.Target == OVATargetLibvirt {
			ext = ".qcow2"
		}
		entries = append(entries, diskEntry{
			srcPath: d.Source,
			base:    base,
			arcPath: fmt.Sprintf("disks/%s%s", base, ext),
		})
	}

	// Phase 1: convert every disk, to know the sizes that the descriptor
	// needs: the one of the file, and the one the guest sees.
	converted := make([]string, len(entries))
	for i := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		e := &entries[i]
		path, cleanup, err := convertToTempFile(ctx, e.srcPath, opts.Target)
		if err != nil {
			return fmt.Errorf("convert disk %s: %w", e.base, err)
		}
		defer cleanup()
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		converted[i], e.size = path, fi.Size()
		if e.virtualSize, _ = qcow2VirtualSize(e.srcPath); e.virtualSize == 0 {
			e.virtualSize = e.size
		}
	}

	// Phase 2: the descriptor. The standard wants it before anything else,
	// and VirtualBox and VMware reject the archive otherwise.
	ovfPath := "domain.ovf"
	ovfBytes := []byte(buildOVF(name, entries, memKB, vcpus, guestOS, string(opts.Target), firmwareIsUEFI(xmlDesc)))
	// VBoxManage rejects manifests that don't list every tar entry
	// (including domain.ovf) with a parse error.
	ovfSum := sha256Hex(ovfBytes)
	if err := writeTarEntry(tw, ovfPath, ovfBytes, 0644); err != nil {
		return err
	}

	// Phase 3: the disks.
	sums := map[string]string{}
	for i, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, sha, err := streamFileToTar(tw, converted[i], e.arcPath, e.size)
		if err != nil {
			return fmt.Errorf("write disk %s: %w", e.base, err)
		}
		sums[e.arcPath] = sha
	}

	// Phase 4: manifest with SHA256 of the OVF and every disk. The
	// manifest is optional in the OVA spec — most consumers don't
	// verify it — but VirtualBox refuses to import if it's present
	// but malformed (e.g. missing the OVF entry), so we keep it
	// complete and well-formed.
	manifest := buildManifest(ovfPath, ovfSum, sums)
	if err := writeTarEntry(tw, "domain.mf", []byte(manifest), 0644); err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}

	// Explicit close: the tar terminator (1024 zero bytes) must be
	// written so external tar readers know the archive is complete.
	if err := tw.Close(); err != nil {
		return fmt.Errorf("close tar writer: %w", err)
	}
	return nil
}

// EstimateOVASize returns the upper bound on the size (in bytes) of the
// .ova that ExportDomainOVA will produce for the given target. Used to
// set Content-Length on the HTTP response so the browser can show a
// progress bar.
func (c *Connector) EstimateOVASize(ctx context.Context, id string, target OVATarget) (int64, error) {
	if err := c.ensureConnected(); err != nil {
		return 0, err
	}
	dom, err := c.lookupDomain(id)
	if err != nil {
		return 0, err
	}
	defer dom.Free()
	xmlDesc, err := dom.GetXMLDesc(0)
	if err != nil {
		return 0, err
	}
	if err := c.validateDisksReadable(xmlDesc); err != nil {
		return 0, err
	}
	disks := c.parseDisksFiltered(xmlDesc, true)
	var total int64
	for _, d := range disks {
		if d.Source == "" {
			continue
		}
		fi, err := os.Stat(d.Source)
		if err != nil {
			continue
		}
		switch target {
		case OVATargetLibvirt:
			// The re-packed qcow2 will be at most the current
			// allocation. (It's usually smaller.)
			total += fi.Size()
		default:
			// VMDK streamOptimized is roughly the qcow2
			// virtual size, sometimes larger. Use the
			// virtual size as the bound and add a 5% margin.
			v, _ := qcow2VirtualSize(d.Source)
			if v == 0 {
				v = fi.Size()
			}
			total += v + v/20
		}
	}
	// OVF (~20KB) + manifest (~1KB) + zstd framing overhead.
	total += 64 * 1024
	return total, nil
}

// EstimateExportSize returns the upper bound on the size of the
// existing .tar.gz WebKVM backup (no re-packing). Used for
// Content-Length on /api/vms/{id}/export.
func (c *Connector) EstimateExportSize(ctx context.Context, id string, compress bool) (int64, error) {
	if err := c.ensureConnected(); err != nil {
		return 0, err
	}
	dom, err := c.lookupDomain(id)
	if err != nil {
		return 0, err
	}
	defer dom.Free()
	xmlDesc, err := dom.GetXMLDesc(0)
	if err != nil {
		return 0, err
	}
	if err := c.validateDisksReadable(xmlDesc); err != nil {
		return 0, err
	}
	disks := c.parseDisksFiltered(xmlDesc, true)
	var total int64
	for _, d := range disks {
		if d.Source == "" {
			continue
		}
		fi, err := os.Stat(d.Source)
		if err != nil {
			continue
		}
		if compress {
			// re-packed qcow2: at most the current allocation
			total += fi.Size()
		} else {
			// sparse-aware: the tar will hold the on-disk
			// allocated bytes. du -b would give us the exact
			// figure, but fi.Size() is a good upper bound
			// since qcow2 doesn't have many holes.
			total += fi.Size()
		}
	}
	// XML + manifest overhead
	total += 16 * 1024
	return total, nil
}

// convertToTempFile runs qemu-img on srcPath and returns the path of
// a temporary file containing the result. The caller MUST call the
// returned cleanup function to remove the file.
//
// We use /var/tmp (on the root filesystem, typically hundreds of GB)
// rather than os.TempDir() (/tmp, which is often a size-limited tmpfs
// and can't hold a full-disk VMDK conversion). /var/tmp is the
// standard location for temp files that may be large and is writable
// by any user (mode 1777).
func convertToTempFile(ctx context.Context, srcPath string, target OVATarget) (string, func(), error) {
	_ = os.Chmod(srcPath, 0644) // best-effort

	tmpDir := "/var/tmp"
	// Pick a temp-file suffix that matches the target format so
	// anyone inspecting /var/tmp during an export (e.g. to confirm
	// qemu-img is making progress) sees the right extension.
	suffix := "*.qcow2"
	if target == OVATargetVMware {
		suffix = "*.vmdk"
	}
	tmp, err := os.CreateTemp(tmpDir, "webkvm-export-"+suffix)
	if err != nil {
		return "", nil, fmt.Errorf("create temp file in %s: %w", tmpDir, err)
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()

	// streamOptimized: monolithic, single-extent, grain
	// table at the start — designed to live inside an OVA.
	args := []string{"convert", "-O", "vmdk", "-o", "subformat=streamOptimized", "-q", srcPath, tmpPath}
	if target == OVATargetLibvirt {
		// -c: cluster packing, drops zero blocks
		// -O qcow2: keep the same format but re-pack densely
		args = []string{"convert", "-c", "-O", "qcow2", "-q", srcPath, tmpPath}
	}
	ctx, stop := netfile.While(ctx, srcPath)
	defer stop()
	if out, err := sysutil.DefaultRunner.Run(ctx, "qemu-img", args...); err != nil {
		_ = os.Remove(tmpPath)
		return "", nil, fmt.Errorf("qemu-img: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return tmpPath, func() { _ = os.Remove(tmpPath) }, nil
}

// streamFileToTar copies an existing file into a tar entry,
// returning the byte count and the SHA256 of the data.
func streamFileToTar(tw *tar.Writer, srcPath, arcName string, declaredSize int64) (int64, string, error) {
	f, err := os.Open(srcPath)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	fi, _ := f.Stat()
	hdrSize := declaredSize
	if hdrSize == 0 && fi != nil {
		hdrSize = fi.Size()
	}
	hdr := &tar.Header{
		Name:    arcName,
		Mode:    0644,
		Size:    hdrSize,
		ModTime: time.Now(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return 0, "", err
	}
	hasher := sha256.New()
	mw := io.MultiWriter(tw, hasher)
	n, err := io.Copy(mw, f)
	if err != nil {
		return n, "", err
	}
	return n, hex.EncodeToString(hasher.Sum(nil)), nil
}

// buildOVF produces a minimal OVF descriptor for the given target.
// We don't try to expose every QEMU feature through OVF — the goal is
// to produce a descriptor that VirtualBox / VMware / Proxmox will
// accept, not to round-trip every QEMU option.
func buildOVF(name string, entries []diskEntry, memKB, vcpus int64, guestOS, targetStr string, uefi bool) string {
	// 1 MiB = 1048576 bytes; OVF memory unit.
	memMB := memKB / 1024
	if memMB == 0 {
		memMB = 512
	}
	if vcpus == 0 {
		vcpus = 1
	}
	ovfOS := ovfOSType(guestOS, targetStr)
	ns := "http://schemas.dmtf.org/ovf/envelope/1"
	rasd := "http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_ResourceAllocationSettingData"
	vssd := "http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_VirtualSystemSettingData"
	xsi := "http://www.w3.org/2001/XMLSchema-instance"

	// Disk section
	var refs strings.Builder
	var disks strings.Builder
	for i, e := range entries {
		fileID := fmt.Sprintf("file%d", i+1)
		diskID := fmt.Sprintf("vmdisk%d", i+1)
		fmt.Fprintf(&refs, `    <File ovf:id="%s" ovf:href="%s" ovf:size="%d"/>
`, fileID, e.arcPath, e.size)
		format := "http://www.vmware.com/interfaces/specifications/vmdk.html#streamOptimized"
		if targetStr == string(OVATargetLibvirt) {
			format = "http://libvirt.org/ovf/qcow2.html"
		}
		// ovf:capacity must be the disk's virtual size (what the
		// guest sees), NOT the on-disk size of the VMDK/qcow2 file.
		// VirtualBox/Proxmox use it to size the resulting disk; if
		// we set it to the compressed size here, the imported VM
		// ends up with a 5 GB disk instead of the original 30 GB.
		fmt.Fprintf(&disks, `      <Disk ovf:capacity="%d" ovf:capacityAllocationUnits="byte" ovf:diskId="%s" ovf:fileRef="%s" ovf:format="%s"/>
`, e.virtualSize, diskID, fileID, format)
	}

	// Hardware items
	var hw strings.Builder
	// CPU
	fmt.Fprintf(&hw, `        <Item>
          <rasd:AllocationUnits>hertz * 10^6</rasd:AllocationUnits>
          <rasd:Description>Number of Virtual CPUs</rasd:Description>
          <rasd:ElementName>%d virtual CPU(s)</rasd:ElementName>
          <rasd:InstanceID>1</rasd:InstanceID>
          <rasd:ResourceType>3</rasd:ResourceType>
          <rasd:VirtualQuantity>%d</rasd:VirtualQuantity>
        </Item>
`, vcpus, vcpus)
	// Memory
	fmt.Fprintf(&hw, `        <Item>
          <rasd:AllocationUnits>byte * 2^20</rasd:AllocationUnits>
          <rasd:Description>Memory Size</rasd:Description>
          <rasd:ElementName>%dMB of memory</rasd:ElementName>
          <rasd:InstanceID>2</rasd:InstanceID>
          <rasd:ResourceType>4</rasd:ResourceType>
          <rasd:VirtualQuantity>%d</rasd:VirtualQuantity>
        </Item>
`, memMB, memMB)
	// Network adapter — E1000 for vmware (universally supported), virtio for libvirt.
	nicName := "E1000"
	if targetStr == string(OVATargetLibvirt) {
		nicName = "virtio-net"
	}
	fmt.Fprintf(&hw, `        <Item>
          <rasd:AllocationUnits></rasd:AllocationUnits>
          <rasd:Connection>VM Network</rasd:Connection>
          <rasd:Description>%s network adapter</rasd:Description>
          <rasd:ElementName>%s 1</rasd:ElementName>
          <rasd:InstanceID>3</rasd:InstanceID>
          <rasd:ResourceType>10</rasd:ResourceType>
        </Item>
`, nicName, nicName)
	// Disk controller. VMware/VirtualBox targets use IDE (ResourceType 5)
	// for maximum portability; the libvirt target uses SCSI (ResourceType 6).
	var controllerType, controllerName string
	if targetStr == string(OVATargetLibvirt) {
		controllerType = "6"
		controllerName = "SCSI Controller"
	} else {
		controllerType = "5"
		controllerName = "IDE Controller"
	}
	fmt.Fprintf(&hw, `        <Item>
          <rasd:Description>%s</rasd:Description>
          <rasd:ElementName>%s</rasd:ElementName>
          <rasd:InstanceID>4</rasd:InstanceID>
          <rasd:ResourceType>%s</rasd:ResourceType>
        </Item>
`, controllerName, controllerName, controllerType)
	// One Item per disk, parented to the controller.
	for i := range entries {
		diskID := fmt.Sprintf("vmdisk%d", i+1)
		hostRes := fmt.Sprintf("ovf:/disk/%s", diskID)
		fmt.Fprintf(&hw, `        <Item>
          <rasd:AddressOnParent>%d</rasd:AddressOnParent>
          <rasd:ElementName>disk-%d</rasd:ElementName>
          <rasd:HostResource>%s</rasd:HostResource>
          <rasd:InstanceID>%d</rasd:InstanceID>
          <rasd:Parent>4</rasd:Parent>
          <rasd:ResourceType>17</rasd:ResourceType>
        </Item>
`, i, i+1, hostRes, 100+i)
	}

	// OVF says nothing about the firmware; this is how VMware does it. Without
	// it, a disk made for UEFI does not boot after the import.
	if uefi {
		hw.WriteString(`      <vmw:Config ovf:required="false" vmw:key="firmware" vmw:value="efi"/>
`)
	}

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<Envelope xmlns="%s" xmlns:ovf="%s" xmlns:rasd="%s" xmlns:vssd="%s" xmlns:xsi="%s" xmlns:vmw="http://www.vmware.com/schema/ovf">
  <References>
%s  </References>
  <DiskSection>
    <Info>List of the virtual disks</Info>
%s  </DiskSection>
  <NetworkSection>
    <Info>The list of logical networks</Info>
    <Network ovf:name="VM Network">
      <Description>The VM Network network</Description>
    </Network>
  </NetworkSection>
  <VirtualSystem ovf:id="%s">
    <Info>A WebKVM-exported virtual machine</Info>
    <Name>%s</Name>
    <OperatingSystemSection ovf:id="100" ovf:version="6" ovf:osType="%s">
      <Info>The kind of installed guest operating system</Info>
      <Description>%s</Description>
    </OperatingSystemSection>
    <VirtualHardwareSection>
      <Info>Virtual hardware requirements</Info>
      <System>%s</System>
%s    </VirtualHardwareSection>
  </VirtualSystem>
</Envelope>
`, ns, ns, rasd, vssd, xsi,
		refs.String(),
		disks.String(),
		xmlEscape(name), xmlEscape(name), xmlEscape(ovfOS), xmlEscape(ovfOS),
		fmt.Sprintf("WebKVM export of %s", xmlEscape(name)),
		hw.String())
}

// buildManifest emits a DMTF OVF manifest with one line per tar
// entry: <path>(sha256)= <hex>. The OVF descriptor entry is listed
// first, then each disk. VirtualBox refuses to import an OVA whose
// manifest is present but malformed (e.g. missing the OVF line), so
// callers must always pass the OVF hash.
func buildManifest(ovfPath, ovfSum string, sums map[string]string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s(sha256)= %s\n", ovfPath, ovfSum)
	for p, s := range sums {
		fmt.Fprintf(&sb, "%s(sha256)= %s\n", p, s)
	}
	return sb.String()
}

// sha256Hex returns the hex-encoded SHA256 of b. Used to build the
// OVF manifest entry.
func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func ovfOSType(guestOS, target string) string {
	g := strings.ToLower(guestOS)
	switch {
	case strings.Contains(g, "win"):
		if target == string(OVATargetVMware) {
			return "windows9_64Guest"
		}
		return "windows"
	case strings.Contains(g, "linux"), strings.Contains(g, "unix"):
		if target == string(OVATargetVMware) {
			return "otherLinux64Guest"
		}
		return "linux"
	default:
		if target == string(OVATargetVMware) {
			return "otherLinux64Guest"
		}
		return "linux"
	}
}

// firmwareIsUEFI reports whether the domain boots with UEFI.
func firmwareIsUEFI(xmlDesc string) bool {
	osBlock := extractField(xmlDesc, "<os")
	return strings.Contains(osBlock, "pflash") || regexp.MustCompile(`<os[^>]*\bfirmware=['"]efi['"]`).MatchString(xmlDesc)
}

func countVCPUs(xmlDesc string) int64 {
	v := extractField(xmlDesc, "<vcpu")
	if v == "" {
		v = extractField(xmlDesc, "<vcpu>")
	}
	if v == "" {
		return 1
	}
	v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "</vcpu>"))
	v = strings.TrimSpace(strings.TrimSuffix(v, "</vcpu"))
	// remove any attributes that may have been included
	if idx := strings.IndexAny(v, " \t\n/>"); idx >= 0 {
		v = v[:idx]
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	if n < 1 {
		return 1
	}
	return n
}

// qcow2VirtualSize returns the virtual size of a qcow2 image by
// asking qemu-img. Used for upper-bound size estimation.
func qcow2VirtualSize(path string) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := sysutil.Stdout(ctx, "qemu-img", "info", "-U", "--output=json", path)
	if err != nil {
		return 0, err
	}
	var info struct {
		VirtualSize int64 `json:"virtual-size"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return 0, err
	}
	return info.VirtualSize, nil
}

// extractField returns the content of the first XML element whose
// opening tag contains the given substring, or "" if not found.
// Example: extractField("<memory unit='KiB'>4194304</memory>", "<memory>")
// returns "4194304". Strips attributes from the opening tag.
func extractField(xml, openTag string) string {
	idx := strings.Index(xml, openTag)
	if idx < 0 {
		return ""
	}
	// Find the closing '>' of the opening tag.
	end := strings.Index(xml[idx:], ">")
	if end < 0 {
		return ""
	}
	open := idx + end + 1
	closeTag := "</" + openTag[1:]
	close := strings.Index(xml[open:], closeTag)
	if close < 0 {
		return ""
	}
	return strings.TrimSpace(xml[open : open+close])
}

// ImportOVA makes a VM from a .ova archive: of ExportDomainOVA, or of another
// product. Each disk is converted to qcow2 in the destination pool, and the VM is
// created like any other on this server, with what the descriptor says of it.
func (c *Connector) ImportOVA(ovaPath, newName, poolName string, opts ImportOpts) (_, _ string, retErr error) {
	if err := c.ensureConnected(); err != nil {
		return "", "", err
	}
	if poolName == "" {
		poolName = c.DiskPoolName()
	}
	poolPath, err := c.GetPoolPath(poolName)
	if err != nil {
		return "", "", fmt.Errorf("get pool path: %w", err)
	}

	// Detect & decompress.
	raw, cleanup, err := openOVAStream(ovaPath)
	if err != nil {
		return "", "", err
	}
	defer cleanup()

	tr := tar.NewReader(raw)
	var ovfData []byte
	diskFiles := map[string][]byte{} // arcName -> raw bytes
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", badInput("the file is damaged, cut short or not an OVA: %v", err)
		}
		if hdr.FileInfo().IsDir() {
			continue
		}
		switch {
		case strings.HasSuffix(hdr.Name, ".ovf"):
			ovfData, err = readAllLimited(tr, maxOVFBytes)
			if err != nil {
				return "", "", err
			}
		case strings.HasPrefix(hdr.Name, "disks/") || strings.HasSuffix(hdr.Name, ".vmdk") || strings.HasSuffix(hdr.Name, ".qcow2"):
			diskFiles[hdr.Name] = nil // we'll read on demand below
		}
	}

	if len(ovfData) == 0 {
		return "", "", badInput("the file has no .ovf descriptor: it is not an OVA")
	}

	// Re-open the tar (the previous one has been consumed) and stream
	// each disk to a temp file we can hand to qemu-img for conversion.
	raw2, cleanup2, err := openOVAStream(ovaPath)
	if err != nil {
		return "", "", err
	}
	defer cleanup2()
	tr2 := tar.NewReader(raw2)

	// Keep the working directory inside the destination pool. This
	// avoids filling /tmp (often a small tmpfs) with disk images.
	workDir, err := os.MkdirTemp(poolPath, ".webkvm-ova-import-*")
	if err != nil {
		return "", "", fmt.Errorf("create work dir in pool: %w", err)
	}
	defer func() { _ = netfile.RemoveAll(workDir) }()
	budget := newDiskBudget(poolPath)

	for {
		hdr, err := tr2.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", err
		}
		if _, ok := diskFiles[hdr.Name]; !ok {
			continue
		}
		// Extract the disk to a temp file — prevent zipslip via Base + prefix check.
		base := filepath.Base(hdr.Name)
		if base == "." || base == "/" || strings.Contains(base, "..") {
			continue
		}
		tmpDisk := filepath.Join(workDir, base)
		if !strings.HasPrefix(filepath.Clean(tmpDisk), filepath.Clean(workDir)+string(os.PathSeparator)) {
			continue
		}
		if err := budget.take(hdr.Size); err != nil {
			return "", "", err
		}
		f, err := os.Create(tmpDisk)
		if err != nil {
			return "", "", err
		}
		if err := saveLimited(f, tr2, hdr.Size); err != nil {
			return "", "", err
		}
		diskFiles[hdr.Name] = []byte(tmpDisk) // reuse the map; the value is now a path
	}

	// Convert each disk to qcow2 in the destination pool.
	ovfStr := string(ovfData)

	// Determine the effective name: caller-supplied, else <Name> in the OVF.
	effectiveName := newName
	if effectiveName == "" {
		if m := regexp.MustCompile(`<Name>([^<]*)</Name>`).FindStringSubmatch(ovfStr); len(m) > 1 {
			effectiveName = vmNameFrom(html.UnescapeString(m[1]))
		}
	}
	if !nameRE.MatchString(effectiveName) {
		return "", "", badInput("the OVA has no usable name: choose one")
	}
	resolvedName, err := c.resolveUniqueDomainName(effectiveName)
	if err != nil {
		return "", "", err
	}
	// Always rewrite the <Name> in the OVF to the resolved value.
	ovfStr = regexp.MustCompile(`<Name>[^<]*</Name>`).ReplaceAllString(ovfStr, "<Name>"+resolvedName+"</Name>")

	// For each disk referenced in the OVF, convert to qcow2 and
	// rewrite the OVF reference to point at the new path. The
	// disk files are named after resolvedName (the unique VM
	// name), with a counter suffix on collision — see
	// vmDiskPath for the full policy.
	var artifacts importedFiles
	defer func() {
		if retErr != nil {
			if err := artifacts.cleanup(); err != nil {
				slog.Warn("ova_import_cleanup", "err", err)
			}
		}
	}()
	ovfStr, convertedDisks, err := rewriteOVFDisks(ovfStr, diskFiles, poolPath, resolvedName, artifacts.record)
	if err != nil {
		return "", "", err
	}

	// Re-register the qcow2 files we just wrote with libvirt. The
	// `qemu-img convert` inside rewriteOVFDisks writes directly to
	// the pool directory, bypassing the volume registry. Without
	// this refresh, the disks are "ghost" volumes — visible on
	// disk and referenced by the new domain XML, but invisible to
	// `virsh vol-list` and /api/storage/volumes. A failure here
	// is not fatal: libvirt doesn't require a volume entry to use
	// a file in a dir pool, and the domain definition below would
	// still succeed.
	if pool, err := c.pool(poolName); err == nil {
		if rerr := c.refresh(pool); rerr != nil {
			slog.Warn("ova_pool_refresh_failed",
				"pool", poolName, "err", rerr.Error())
		}
		pool.Free()
	} else {
		slog.Warn("ova_pool_lookup_failed",
			"pool", poolName, "err", err.Error())
	}

	req, disks, err := ovfMachine(ovfStr, convertedDisks)
	if err != nil {
		return "", "", err
	}
	req.StoragePool, req.ExistingDiskPool, req.ExistingDiskName = poolName, poolName, disks[0]
	req.Network, req.Autostart = opts.Network, opts.Autostart
	if req.Network == "" && c.resolveNetworkKind("") == "" && c.resolveNetworkKind("default") != "" {
		req.Network = "default" // no bridge on the LAN
	}
	if opts.VCPUs > 0 {
		req.VCPUs = opts.VCPUs
	}
	if opts.RAMMB > 0 {
		req.RAMMB = int64(opts.RAMMB)
	}
	vm, err := c.CreateDomain(req)
	if err != nil {
		return "", "", err
	}
	for _, disk := range disks[1:] {
		err := c.AttachDisk(vm.ID, models.AttachDiskRequest{Device: "disk", Bus: req.DiskBus, Source: filepath.Join(poolPath, disk), Force: true})
		if err != nil {
			err = fmt.Errorf("attach disk %s: %w", disk, err)
			return "", "", errors.Join(err, c.DeleteDomain(vm.ID))
		}
	}
	artifacts.report(c, poolName, opts.OnArtifacts)
	return vm.ID, resolvedName, nil
}

// vmNameFrom makes a valid VM name of the free text of a descriptor.
func vmNameFrom(s string) string {
	s = strings.Trim(regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(s, "-"), "._-")
	return strings.TrimRight(s[:min(len(s), 60)], "._-")
}

// openOVAStream opens ovaPath, auto-detects whether it's compressed
// with gzip or zstd, and returns a reader positioned at the start of
// the tar payload plus a cleanup function the caller must invoke.
func openOVAStream(ovaPath string) (io.Reader, func(), error) {
	if err := filesAnswer(ovaPath); err != nil {
		return nil, nil, err
	}
	f, err := os.Open(ovaPath)
	if err != nil {
		return nil, nil, err
	}
	br := bufio.NewReader(f)
	head, _ := br.Peek(4)
	if len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		return gz, func() { gz.Close(); f.Close() }, nil
	}
	if len(head) >= 4 && head[0] == 0x28 && head[1] == 0xb5 && head[2] == 0x2f && head[3] == 0xfd {
		// Single-threaded, low-memory decode: a multi-GB backup
		// streamed through the decoder must not balloon the
		// process RSS (the OOM killer would reap the backend mid-
		// import). Concurrency 1 + Lowmem trades a little speed
		// for a much smaller decoder window.
		zr, err := zstd.NewReader(br,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderLowmem(true),
			zstd.WithDecoderMaxMemory(512<<20),
		)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		return zr, func() { zr.Close(); f.Close() }, nil
	}
	// Plain tar
	return br, func() { f.Close() }, nil
}

// rewriteOVFDisks walks the OVF, finds File ovf:href="disks/..."
// references, and rewrites them to point at the qcow2 file we just
// converted into the destination pool. The disk is named after
// vmName (the resolved, unique VM name) using vmDiskPath — the
// first disk becomes <vmName>.qcow2, subsequent disks become
// <vmName>-2.qcow2, etc. Returns the rewritten OVF.
// It returns an error if any disk could not be converted, so the import
// aborts instead of registering a domain whose backing file is not the
// format its XML declares.
//
// The returned set holds the base names of the disks written by THIS import;
// ovfToLibvirtXML only accepts those, so an OVF can never reference another
// file that already lives in the pool (audit #5).
func rewriteOVFDisks(ovf string, diskFiles map[string][]byte, poolPath, vmName string, record func(string)) (string, map[string]bool, error) {
	var convErr error
	converted := map[string]bool{}
	// Match both ovf:href="disks/..." and bare ovf:href="..."
	re := regexp.MustCompile(`ovf:href="([^"]+)"`)
	// Track per-import disk counter so the first disk lands at
	// <vmName>.qcow2, the second at <vmName>-2.qcow2, etc. We
	// re-resolve the path each time so collisions with files
	// that already exist in the pool are handled by vmDiskPath.
	diskCounter := 0
	out := re.ReplaceAllStringFunc(ovf, func(match string) string {
		sm := re.FindStringSubmatch(match)
		if len(sm) < 2 {
			return match
		}
		arcName := sm[1]
		tmpPathBytes, ok := diskFiles[arcName]
		if !ok {
			if strings.HasPrefix(arcName, "disks/") {
				tmpPathBytes, ok = diskFiles[strings.TrimPrefix(arcName, "disks/")]
			} else {
				tmpPathBytes, ok = diskFiles["disks/"+arcName]
			}
		}
		if !ok {
			if ovfHrefLooksLikeDisk(arcName) && convErr == nil {
				convErr = fmt.Errorf("OVF references disk %q that is not present in the archive", filepath.Base(arcName))
			}
			return match
		}
		tmpPath := string(tmpPathBytes)

		// Resolve the final destination name in the pool.
		// Use the resolvedName (not the request newName) so the
		// disk file matches the actual VM name libvirt will
		// register after collision resolution.
		probe := vmName
		if diskCounter > 0 {
			probe = fmt.Sprintf("%s-%d", vmName, diskCounter+1)
		}
		qcow2Path, perr := VMDiskPath(poolPath, probe, ".qcow2")
		if perr != nil {
			// Fall back to the basename if vmDiskPath
			// rejects the input (should not happen — the
			// caller has already validated vmName).
			qcow2Path = filepath.Join(poolPath, filepath.Base(arcName))
		}

		// Convert to qcow2 at the final destination — ensure qcow2Path is within poolPath.
		if strings.Contains(qcow2Path, "..") {
			return match
		}
		if rel, rerr := filepath.Rel(poolPath, qcow2Path); rerr != nil || strings.HasPrefix(rel, "..") || rel == ".." {
			return match
		}
		if !strings.HasPrefix(filepath.Clean(qcow2Path), filepath.Clean(poolPath)+string(os.PathSeparator)) {
			return match
		}
		// Untrusted image: refuse backing files, data-files and vmdk extents
		// outside the file, convert with an explicit -f, never overwrite
		// (audit #6).
		declared := imgsafe.FormatFromExt(tmpPath)
		if declared == "" {
			convErr = fmt.Errorf("disk %s has an unsupported image format", filepath.Base(arcName))
			return match
		}
		if err := imgsafe.Convert(context.Background(), tmpPath, qcow2Path, declared, 0o666, sysutil.DiskTimeout); err != nil {
			convErr = fmt.Errorf("convert %s to qcow2: %v", filepath.Base(arcName), err)
			return match
		}
		if record != nil {
			record(qcow2Path)
		}
		diskCounter++
		converted[filepath.Base(qcow2Path)] = true
		// Rewrite href to point to the newly converted qcow2 image in the pool
		return fmt.Sprintf("ovf:href=\"disks/%s\"", filepath.Base(qcow2Path))
	})
	return out, converted, convErr
}

// ovfHrefLooksLikeDisk mirrors the filter ovfToLibvirtXML applies to
// References/File entries.
func ovfHrefLooksLikeDisk(href string) bool {
	ext := strings.ToLower(filepath.Ext(href))
	return strings.HasPrefix(href, "disks/") || ext == ".qcow2" || ext == ".vmdk" || ext == ".img" || ext == ".raw"
}

// ovfMachine reads from the descriptor the VM to create, and its disks. What it
// does not say (the firmware, in most products) gets a value that boots anywhere.
//
// allowedDisks is the set of disk base names written by the current import
// (see rewriteOVFDisks); any other disk-looking href is rejected.
func ovfMachine(ovf string, allowedDisks map[string]bool) (models.CreateVMRequest, []string, error) {
	var doc struct {
		VirtualSystem struct {
			Name            string `xml:"Name"`
			OperatingSystem struct {
				Type        string `xml:"osType,attr"`
				Description string `xml:"Description"`
			} `xml:"OperatingSystemSection"`
			VirtualHardware struct {
				System string `xml:"System"`
				Items  []struct {
					ResourceType    int    `xml:"ResourceType"`
					AllocationUnits string `xml:"AllocationUnits"`
					VirtualQuantity int64  `xml:"VirtualQuantity"`
				} `xml:"Item"`
				Config []struct {
					Key   string `xml:"key,attr"`
					Value string `xml:"value,attr"`
				} `xml:"Config"`
			} `xml:"VirtualHardwareSection"`
			// Only VirtualBox writes this one.
			VBoxFirmware struct {
				Type string `xml:"type,attr"`
			} `xml:"Machine>Hardware>Firmware"`
		} `xml:"VirtualSystem"`
		References struct {
			Files []struct {
				Href string `xml:"href,attr"`
			} `xml:"File"`
		} `xml:"References"`
	}
	req := models.CreateVMRequest{VCPUs: 1, RAMMB: 1024, Firmware: "seabios", OSType: "linux"}
	if err := xmlDecode([]byte(ovf), &doc); err != nil {
		return req, nil, badInput("the .ovf descriptor cannot be read: %v", err)
	}
	vs := &doc.VirtualSystem
	if req.Name = vs.Name; req.Name == "" {
		return req, nil, badInput("the .ovf descriptor has no VirtualSystem/Name")
	}
	hw := &vs.VirtualHardware
	for _, it := range hw.Items {
		switch {
		case it.VirtualQuantity <= 0:
		case it.ResourceType == 3:
			req.VCPUs = int(it.VirtualQuantity)
		case it.ResourceType == 4:
			req.RAMMB = ovfMegabytes(it.VirtualQuantity, it.AllocationUnits)
		}
	}
	if strings.EqualFold(vs.VBoxFirmware.Type, "EFI") {
		req.Firmware = "uefi"
	}
	for _, c := range hw.Config {
		if c.Key == "firmware" && strings.EqualFold(c.Value, "efi") {
			req.Firmware = "uefi"
		}
	}
	if strings.Contains(strings.ToLower(vs.OperatingSystem.Type+" "+vs.OperatingSystem.Description), "win") {
		req.OSType = "windows"
	}
	// A guest of another product may lack the virtio drivers.
	if !strings.HasPrefix(strings.TrimSpace(hw.System), "WebKVM") {
		req.DiskBus, req.NetworkModel, req.VideoModel = "sata", "e1000e", "vga"
	}

	var disks []string
	for _, f := range doc.References.Files {
		if !ovfHrefLooksLikeDisk(f.Href) {
			continue
		}
		base := filepath.Base(f.Href)
		if !allowedDisks[base] {
			return req, nil, badInput("the .ovf descriptor names the disk %q, which is not in the file", base)
		}
		disks = append(disks, base)
	}
	if len(disks) == 0 {
		return req, nil, badInput("the .ovf descriptor has no disks")
	}
	return req, disks, nil
}

// ovfMegabytes reads an amount of memory. Its unit is megabytes unless it says
// otherwise, in the notation of the standard or by its name.
func ovfMegabytes(n int64, unit string) int64 {
	unit = strings.ToLower(strings.ReplaceAll(unit, " ", ""))
	switch {
	case strings.Contains(unit, "2^30"), strings.HasPrefix(unit, "giga"), unit == "gb":
		return n << 10
	case strings.Contains(unit, "2^10"), strings.HasPrefix(unit, "kilo"), unit == "kb":
		return n >> 10
	case unit == "byte", unit == "bytes":
		return n >> 20
	}
	return n
}

// xmlDecode is encoding/xml.Unmarshal; aliased here so callers in
// this file can use the short name without polluting the import
// list.
func xmlDecode(data []byte, v interface{}) error {
	return _xmlUnmarshal(data, v)
}

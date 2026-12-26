package libvirt

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"libvirt.org/go/libvirt"

	"webkvm/internal/backupstore"
	"webkvm/internal/imgsafe"
	"webkvm/internal/sysutil"
)

// The UEFI firmware of a VM is a program, the same for all, and a small file of
// its own with its variables: what to boot, and the keys of Secure Boot. Without
// that file, a system that is not where the firmware looks by itself does not
// boot.

var (
	// ErrBadFirmware is returned for a firmware that does not exist.
	ErrBadFirmware = errors.New("firmware must be uefi or seabios")
	// ErrSecureBootNeedsUEFI is returned for Secure Boot on a VM that cannot
	// have it.
	ErrSecureBootNeedsUEFI = errors.New("secure boot needs UEFI firmware and the q35 chipset")
)

var (
	osRe        = regexp.MustCompile(`(?s)<os\b[^>]*>.*?</os>`)
	pflashRe    = regexp.MustCompile(`\s*<loader\b[^>]*\btype=['"]pflash['"][^>]*>([^<]*)</loader>`)
	nvramRe     = regexp.MustCompile(`(?s)\s*<nvram\b(?:[^>]*/>|[^>]*>(.*?)</nvram>)`)
	templateRe  = regexp.MustCompile(`<nvram\b[^>]*\btemplate=['"]([^'"]*)['"]`)
	nvramTypeRe = regexp.MustCompile(`\s+type=['"][^'"]*['"]`)
	fwBlockRe   = regexp.MustCompile(`(?s)\s*<firmware>.*?</firmware>`)
	fwAttrRe    = regexp.MustCompile(`^(<os\b[^>]*?)\s+firmware=['"][^'"]*['"]`)
	smmRe       = regexp.MustCompile(`(?s)\s*<smm\b(?:[^>]*/>|[^>]*>.*?</smm>)`)
	secureRe    = regexp.MustCompile(`<loader\b[^>]*\bsecure=['"]yes['"]`)
)

func hasUEFI(xmlDesc string) bool {
	block := osRe.FindString(xmlDesc)
	return pflashRe.MatchString(block) || fwAttrRe.MatchString(block)
}

func hasSecureBoot(xmlDesc string) bool { return secureRe.MatchString(xmlDesc) }

// uefiXML is the part of <os> that gives a VM its UEFI firmware.
func uefiXML(name string, secure bool) string {
	loader, vars := fmt.Sprintf("<loader readonly='yes' type='pflash'>%s</loader>", ovmfCode), ovmfVarsTemplate
	if secure {
		loader, vars = fmt.Sprintf("<loader readonly='yes' secure='yes' type='pflash'>%s</loader>", ovmfCodeSecboot), ovmfVarsSecboot
	}
	return fmt.Sprintf("%s\n    <nvram template='%s'>%s/%s_VARS.fd</nvram>", loader, vars, nvramDir, name)
}

// setFirmware changes the firmware of a VM: the BIOS, UEFI, or UEFI with Secure
// Boot. The variables start again, because Secure Boot has its keys in them.
func setFirmware(xmlDesc string, uefi, secure bool) (string, error) {
	if secure && (!uefi || !strings.Contains(attrValue(osRe.FindString(xmlDesc), "machine"), "q35")) {
		return "", ErrSecureBootNeedsUEFI
	}
	name := extractTagValue(xmlDesc, "name")
	xmlDesc = osRe.ReplaceAllStringFunc(xmlDesc, func(block string) string {
		for _, re := range []*regexp.Regexp{pflashRe, nvramRe, fwBlockRe} {
			block = re.ReplaceAllString(block, "")
		}
		block = fwAttrRe.ReplaceAllString(block, "$1")
		if uefi {
			block = strings.Replace(block, "</type>", "</type>\n    "+uefiXML(name, secure), 1)
		}
		return block
	})
	xmlDesc = smmRe.ReplaceAllString(xmlDesc, "")
	if secure {
		xmlDesc = strings.Replace(xmlDesc, "<features>", "<features>\n    <smm state='on'/>", 1)
	}
	return xmlDesc, nil
}

// firmwareOfHost leaves the choice of the UEFI firmware to libvirt when the VM
// comes from a host that has it in another place, as another distribution does.
func firmwareOfHost(xmlStr string, exists func(string) bool) string {
	return osRe.ReplaceAllStringFunc(xmlStr, func(block string) string {
		loader := pflashRe.FindStringSubmatch(block)
		if loader == nil {
			return block
		}
		template := templateRe.FindStringSubmatch(block)
		if exists(strings.TrimSpace(loader[1])) && (template == nil || exists(template[1])) {
			return block
		}
		secure := "no"
		if secureRe.MatchString(loader[0]) {
			secure = "yes"
		}
		for _, re := range []*regexp.Regexp{pflashRe, nvramRe, fwBlockRe} {
			block = re.ReplaceAllString(block, "")
		}
		if !fwAttrRe.MatchString(block) {
			block = strings.Replace(block, "<os", "<os firmware='efi'", 1)
		}
		return strings.Replace(block, "</type>", "</type>\n    <firmware>\n      <feature enabled='"+secure+"' name='secure-boot'/>\n    </firmware>", 1)
	})
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// withoutNVRAMFile lets libvirt give the VM a file of its own.
func withoutNVRAMFile(xmlDesc string) string {
	return nvramRe.ReplaceAllStringFunc(xmlDesc, func(m string) string {
		if !templateRe.MatchString(m) {
			return ""
		}
		tag, _, _ := strings.Cut(m, ">")
		return nvramTypeRe.ReplaceAllString(strings.TrimSuffix(tag, "/"), "") + "/>"
	})
}

// giveNVRAM puts the variables in the file that libvirt chose for the VM.
func giveNVRAM(dom *libvirt.Domain, vars []byte) error {
	xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		return err
	}
	return writeNVRAM(backupstore.NVRAMPath(xmlDesc), vars)
}

func writeNVRAM(path string, vars []byte) error {
	if path == "" {
		return errors.New("the VM has no file for them")
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".webkvm-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(vars)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	// QEMU runs as the owner of the folder.
	if fi, serr := os.Stat(dir); serr == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			_ = os.Chown(f.Name(), int(st.Uid), int(st.Gid))
		}
	}
	return os.Rename(f.Name(), path)
}

// restoreNVRAM gives an imported VM the variables of its archive.
func restoreNVRAM(dom *libvirt.Domain, vars []byte) error {
	xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		return err
	}
	template := templateRe.FindStringSubmatch(xmlDesc)
	if template == nil {
		return errors.New("the VM has no UEFI firmware here")
	}
	if vars, err = nvramLike(template[1], vars); err != nil {
		return err
	}
	return writeNVRAM(backupstore.NVRAMPath(xmlDesc), vars)
}

const qcow2Magic = "QFI\xfb"

// nvramLike returns the variables in the format of the template. Distributions
// have the same firmware in two sizes, which do not understand each other, and
// some keep the variables as qcow2.
func nvramLike(template string, vars []byte) ([]byte, error) {
	want, err := os.ReadFile(template) // lgtm[go/path-injection] - libvirt accepted it as firmware
	if err != nil {
		return nil, err
	}
	if len(vars) == 0 || nvramSize(vars) != nvramSize(want) {
		return nil, errors.New("the firmware of this host keeps them in another way")
	}
	from, to := nvramFormat(vars), nvramFormat(want)
	if from == "qcow2" {
		// It comes from outside: it may not point to other files.
		if err := imgsafe.CheckStandaloneQCOW2Header(bytes.NewReader(vars)); err != nil {
			return nil, err
		}
	}
	if from == to {
		return vars, nil
	}
	dir, err := os.MkdirTemp("", "webkvm-nvram-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in, out := filepath.Join(dir, "in"), filepath.Join(dir, "out")
	if err := os.WriteFile(in, vars, 0o600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if msg, err := sysutil.DefaultRunner.Run(ctx, "qemu-img", "convert", "-q", "-f", from, "-O", to, in, out); err != nil {
		return nil, fmt.Errorf("qemu-img convert: %w (%s)", err, strings.TrimSpace(string(msg)))
	}
	return os.ReadFile(out)
}

func nvramFormat(data []byte) string {
	if bytes.HasPrefix(data, []byte(qcow2Magic)) {
		return "qcow2"
	}
	return "raw"
}

// nvramSize is what the VM sees: a qcow2 file has it in its header.
func nvramSize(data []byte) uint64 {
	if nvramFormat(data) == "qcow2" {
		if len(data) < 32 {
			return 0
		}
		return binary.BigEndian.Uint64(data[24:32])
	}
	return uint64(len(data))
}

// managesNVRAM is false when the files of the VMs are not on this host.
func (c *Connector) managesNVRAM() bool {
	driver, err := c.conn.GetType()
	return err == nil && driver == "QEMU" && !c.isRemote()
}

// nvramFiles tells which VMs use each file of variables.
func (c *Connector) nvramFiles() (map[string][]string, error) {
	doms, err := c.conn.ListAllDomains(0)
	if err != nil {
		return nil, err
	}
	files := map[string][]string{}
	for i := range doms {
		if xmlDesc, err := doms[i].GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE); err == nil {
			if path := backupstore.NVRAMPath(xmlDesc); path != "" {
				if uuid, err := doms[i].GetUUIDString(); err == nil {
					files[path] = append(files[path], uuid)
				}
			}
		}
		doms[i].Free()
	}
	return files, nil
}

// nvramPathOf is the file that libvirt gives to a VM with that name, in the
// format of the one it has now.
func nvramPathOf(name, path string) string {
	return filepath.Join(nvramDir, name+"_VARS"+filepath.Ext(path))
}

// hasOwnNVRAM is also true for a file that someone put elsewhere on purpose.
func hasOwnNVRAM(name, path string) bool {
	return path == "" || filepath.Dir(path) != nvramDir || strings.HasPrefix(filepath.Base(path), name+"_VARS.")
}

// nvramShared tells whether another VM uses the same file, as the clones made
// before 0.1.24 do. When it cannot know, it says so.
func (c *Connector) nvramShared(dom *libvirt.Domain) bool {
	if !c.managesNVRAM() {
		return false
	}
	xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		return true
	}
	path := backupstore.NVRAMPath(xmlDesc)
	if path == "" {
		return false
	}
	files, err := c.nvramFiles()
	return err != nil || len(files[path]) > 1
}

// ownNVRAM moves a VM to a file of variables with its own name, because libvirt
// gives new VMs a file by their name, and a renamed VM keeps the one it had. It
// returns the domain to use from now on.
func (c *Connector) ownNVRAM(dom *libvirt.Domain, files map[string][]string) (*libvirt.Domain, error) {
	if !c.managesNVRAM() {
		return dom, nil
	}
	xmlDesc, err := dom.GetXMLDesc(libvirt.DOMAIN_XML_INACTIVE)
	if err != nil {
		return dom, err
	}
	name, err := dom.GetName()
	if err != nil {
		return dom, err
	}
	path := backupstore.NVRAMPath(xmlDesc)
	if hasOwnNVRAM(name, path) {
		return dom, nil
	}
	own := nvramPathOf(name, path)
	if len(files[own]) > 0 {
		return dom, fmt.Errorf("%s belongs to another VM", own)
	}
	moved := nvramRe.ReplaceAllStringFunc(xmlDesc, func(m string) string {
		return strings.Replace(m, path, own, 1)
	})
	if backupstore.NVRAMPath(moved) != own {
		return dom, fmt.Errorf("cannot change the path %s", path)
	}
	vars, err := backupstore.ReadNVRAM(xmlDesc)
	if err != nil {
		return dom, err
	}
	undo := func() error { return nil }
	switch {
	case vars == nil:
	case len(files[path]) < 2:
		// Renamed, not copied: if the VM is running, QEMU goes on with the file.
		if err := os.Rename(path, own); err != nil {
			return dom, err
		}
		undo = func() error { return os.Rename(own, path) }
	default:
		if err := writeNVRAM(own, vars); err != nil {
			return dom, err
		}
		undo = func() error { return os.Remove(own) }
	}
	newDom, err := c.defineDomain(moved, TrustedDomain)
	if err != nil {
		return dom, errors.Join(err, undo())
	}
	dom.Free()
	slog.Info("uefi_variables_moved", "vm", name, "from", path, "to", own)
	return newDom, nil
}

// dropNVRAM removes the files that only this VM used, so that libvirt makes
// them again from the template.
func (c *Connector) dropNVRAM(dom *libvirt.Domain, paths []string) {
	if len(paths) == 0 || !c.managesNVRAM() {
		return
	}
	uuid, err := dom.GetUUIDString()
	if err != nil {
		return
	}
	files, err := c.nvramFiles()
	if err != nil {
		slog.Warn("uefi_variables_not_removed", "vm", uuid, "err", err)
		return
	}
	for _, path := range paths {
		if !slices.ContainsFunc(files[path], func(u string) bool { return u != uuid }) {
			removeNVRAM(path)
		}
	}
}

func removeNVRAM(path string) {
	if path == "" || filepath.Dir(path) != nvramDir {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("uefi_variables_not_removed", "path", path, "err", err)
	}
}

// freeNVRAM makes sure that a VM about to have that name starts with variables
// of its own: no other VM uses the file, and there is none of a deleted one.
func (c *Connector) freeNVRAM(name string) {
	if !c.managesNVRAM() {
		return
	}
	files, err := c.nvramFiles()
	if err != nil {
		slog.Warn("uefi_variables_not_checked", "vm", name, "err", err)
		return
	}
	for _, ext := range []string{".fd", ".qcow2"} {
		path := nvramPathOf(name, ext)
		for _, uuid := range files[path] {
			dom, err := c.conn.LookupDomainByUUIDString(uuid)
			if err != nil {
				continue
			}
			if dom, err = c.ownNVRAM(dom, files); err != nil {
				slog.Warn("uefi_variables_shared", "vm", name, "with", uuid, "err", err)
			}
			dom.Free()
		}
		if len(files[path]) == 0 {
			removeNVRAM(path)
		}
	}
}

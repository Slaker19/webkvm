// One-shot migration: rename disk files in storage pools to the
// new VM-name-based format. Replaces the old patterns:
//
//	*<unix-timestamp>.*            (e.g. "ubuntu-1-1782508261.1782283212")
//	*-restored-YYYY-MM-DDTHH-MM-SS.* (recent v10 format)
//
// with the canonical new format:
//
//	<vmName>.qcow2                 (first disk)
//	<vmName>-2.qcow2, -3, ...      (re-imports / multi-disk)
//
// The migration walks every libvirt domain, finds the disk files
// it references that do NOT match the new format, and renames
// them. Orphan files (no domain references them) are reported
// but left in place unless --cleanup-orphans is passed.
//
// Usage: sudo -E /usr/local/bin/webkvm --migrate-disk-names [--dry-run] [--cleanup-orphans]
package main

import (
	"bytes"
	"encoding/xml"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"libvirt.org/go/libvirt"
	"webkvm/internal/config"
	vmmlibvirt "webkvm/internal/libvirt"
)

func main() {
	dryRun := flag.Bool("dry-run", false, "log actions without performing them")
	cleanupOrphans := flag.Bool("cleanup-orphans", false, "delete pool files that no domain references (DANGEROUS; review the dry-run first)")
	flag.Parse()

	if os.Geteuid() != 0 {
		die("must be run as root (try: sudo webkvm --migrate-disk-names)")
	}

	cfg, err := config.Load()
	if err != nil {
		die("config: %v", err)
	}

	conn := vmmlibvirt.NewConnector(cfg.LibvirtURI, cfg)
	if err := conn.Open(); err != nil {
		die("open libvirt: %v", err)
	}
	defer conn.Close()
	if !conn.IsConnected() {
		die("libvirt not connected")
	}
	libvirtConn := conn.Get()

	// Build map: file basename -> []domainName for every disk
	// referenced by any domain.
	domainForFile := map[string][]string{}
	domainXMLByName := map[string]string{}

	doms, err := libvirtConn.ListAllDomains(0)
	if err != nil {
		die("list domains: %v", err)
	}
	for i := range doms {
		name, _ := doms[i].GetName()
		xml, _ := doms[i].GetXMLDesc(0)
		doms[i].Free()
		domainXMLByName[name] = xml
		for _, src := range extractSourceFiles(xml) {
			base := filepath.Base(src)
			domainForFile[base] = append(domainForFile[base], name)
		}
	}

	pools, err := libvirtConn.ListAllStoragePools(0)
	if err != nil {
		die("list pools: %v", err)
	}

	stats := struct{ renamed, skipped, orphans, errors int }{}

	for i := range pools {
		poolName, _ := pools[i].GetName()
		// Only auto-migrate dir pools — netfs/rBD/etc. have
		// different semantics that we don't want to touch.
		xml, _ := pools[i].GetXMLDesc(0)
		pools[i].Free()
		if !strings.Contains(xml, `type='dir'`) {
			slog.Info("skip_non_dir_pool", "pool", poolName)
			continue
		}
		// Skip ISO library pools — their files are user-uploaded
		// ISOs, not VM disks. The disk-naming policy doesn't
		// apply to them.
		//
		// Matching only config.ISOPoolName was never enough: it
		// missed both the per-purpose <volume>-isos pools the
		// init-disk flow creates and, since the v2.5 rename, the
		// legacy "ISOS" library on any install that has not been
		// started on the new version yet. Either miss renames the
		// operator's install media as if it were VM disks.
		if isISOPool(poolName) {
			slog.Info("skip_iso_pool", "pool", poolName)
			continue
		}
		poolPath := extractPoolPath(xml)
		if poolPath == "" {
			continue
		}

		slog.Info("migrate_pool", "pool", poolName, "path", poolPath)
		if err := migratePool(poolPath, domainForFile, domainXMLByName, libvirtConn, *dryRun, *cleanupOrphans, &stats); err != nil {
			slog.Error("migrate_pool_failed", "pool", poolName, "err", err)
			stats.errors++
		}
	}

	fmt.Printf("\n=== summary ===\n")
	fmt.Printf("renamed:    %d\n", stats.renamed)
	fmt.Printf("skipped:    %d (collision or no-name available)\n", stats.skipped)
	fmt.Printf("orphans:    %d (no domain reference; %s)\n", stats.orphans,
		boolStr(*cleanupOrphans, "deleted", "left in place"))
	fmt.Printf("errors:     %d\n", stats.errors)
	if *dryRun {
		fmt.Printf("\n(this was a DRY RUN; no changes were made)\n")
	}
}

func migratePool(poolPath string, domainForFile map[string][]string,
	domainXMLByName map[string]string, conn *libvirt.Connect,
	dryRun, cleanupOrphans bool,
	stats *struct{ renamed, skipped, orphans, errors int }) error {

	entries, err := os.ReadDir(poolPath)
	if err != nil {
		return fmt.Errorf("read dir: %w", err)
	}

	// Build set of all "new format" basenames for any known
	// domain, so we can identify files that need migration.
	newFormatRE := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}(-\d+)?\.qcow2$`)
	_ = newFormatRE // not used directly; we check per-domain below

	// Cache of new-format check: for a given (domainName,
	// basename) pair, is the basename already in the new format?
	isNewFormat := func(domName, base string) bool {
		pattern := fmt.Sprintf(`^%s(-\d+)?\.qcow2$`, regexp.QuoteMeta(domName))
		re := regexp.MustCompile(pattern)
		return re.MatchString(base)
	}

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		base := e.Name()
		referencedBy := domainForFile[base]

		// Orphan: no domain references this file.
		if len(referencedBy) == 0 {
			// Skip snapshot/backup files that the webkvm
			// conventions expect to be present (e.g.
			// "vmname.snap" internal snapshots). The
			// migrate step would never touch those
			// because the migration key is the basename
			// pattern, not the libvirt domain binding.
			// We can't perfectly distinguish orphan data
			// from orphan garbage, so the policy is:
			// log, and only delete with --cleanup-orphans.
			slog.Warn("orphan_file", "path", filepath.Join(poolPath, base))
			stats.orphans++
			if cleanupOrphans && !dryRun {
				if err := os.Remove(filepath.Join(poolPath, base)); err != nil {
					slog.Error("orphan_remove_failed", "base", base, "err", err)
					stats.errors++
				} else {
					slog.Info("orphan_removed", "base", base)
				}
			}
			continue
		}

		// Ambiguous: file is referenced by more than one
		// domain. We can't safely rename it (different VMs
		// might want different names).
		if len(referencedBy) > 1 {
			slog.Warn("ambiguous_reference",
				"base", base, "domains", referencedBy)
			stats.skipped++
			continue
		}

		domName := referencedBy[0]
		// Already in the new format?
		if isNewFormat(domName, base) {
			continue
		}

		// Compute the new name.
		newPath, err := vmmlibvirt.VMDiskPath(poolPath, domName, ".qcow2")
		if err != nil {
			slog.Error("resolve_new_name_failed", "base", base, "vm", domName, "err", err)
			stats.errors++
			continue
		}
		newBase := filepath.Base(newPath)
		if newBase == base {
			// vmDiskPath returned the same name; no
			// migration needed.
			continue
		}

		oldPath := filepath.Join(poolPath, base)
		action := "rename"
		if dryRun {
			action = "would_rename"
		}
		slog.Info(action, "from", oldPath, "to", newPath, "vm", domName)

		if dryRun {
			stats.renamed++
			continue
		}

		// Rewrite only the exact file attribute before moving anything.
		domainXML := domainXMLByName[domName]
		newXML := strings.ReplaceAll(domainXML, sourceFileAttribute(oldPath), sourceFileAttribute(newPath))
		if newXML == domainXML {
			slog.Warn("xml_path_not_found", "vm", domName, "old", oldPath)
			stats.skipped++
			continue
		}

		// Move the file.
		if err := os.Rename(oldPath, newPath); err != nil {
			slog.Error("rename_failed", "from", oldPath, "to", newPath, "err", err)
			stats.errors++
			continue
		}

		// Update the domain XML.
		dom, err := conn.DomainDefineXML(newXML)
		if err != nil {
			if rollbackErr := os.Rename(newPath, oldPath); rollbackErr != nil {
				slog.Error("rename_rollback_failed", "from", newPath, "to", oldPath, "err", rollbackErr)
			}
			slog.Error("xml_define_failed", "vm", domName, "err", err)
			stats.errors++
			continue
		}
		dom.Free()
		// Libvirt replaces the persistent definition. Carry this edit into
		// the next rename for this domain, including renames in other pools.
		domainXMLByName[domName] = newXML
		stats.renamed++
	}

	// Refresh the pool so the new names show up in vol-list.
	if !dryRun && stats.renamed > 0 {
		if pool, err := conn.LookupStoragePoolByName(filepath.Base(poolPath)); err == nil {
			if rerr := pool.Refresh(0); rerr != nil {
				slog.Warn("pool_refresh_failed", "pool", poolPath, "err", rerr)
			}
			pool.Free()
		}
	}
	return nil
}

func sourceFileAttribute(path string) string {
	var escaped bytes.Buffer
	_ = xml.EscapeText(&escaped, []byte(path))
	return " file='" + strings.NewReplacer("&#39;", "&apos;", "&#34;", "&quot;").Replace(escaped.String()) + "'"
}

// extractSourceFiles returns the primary file sources for VM disks.
func extractSourceFiles(desc string) []string {
	var domain struct {
		Disks []struct {
			Device string `xml:"device,attr"`
			Source struct {
				File string `xml:"file,attr"`
			} `xml:"source"`
		} `xml:"devices>disk"`
	}
	if err := xml.Unmarshal([]byte(desc), &domain); err != nil {
		return nil
	}
	var files []string
	for _, disk := range domain.Disks {
		if disk.Device == "disk" && disk.Source.File != "" {
			files = append(files, disk.Source.File)
		}
	}
	return files
}

// extractPoolPath mirrors the helper in libvirt/pool_xml.go;
// duplicated here to avoid an import cycle with the libvirt
// package (which is what we're migrating).
func extractPoolPath(xml string) string {
	start := "<path>"
	i := strings.Index(xml, start)
	if i < 0 {
		return ""
	}
	i += len(start)
	e := strings.Index(xml[i:], "</path>")
	if e < 0 {
		return ""
	}
	return xml[i : i+e]
}

// isISOPool reports whether a pool holds install media rather than VM
// disks: the built-in library under either its current or its pre-v2.5
// name, or any per-purpose <volume>-isos pool from the init-disk flow.
func isISOPool(name string) bool {
	if strings.EqualFold(name, config.ISOPoolName) || strings.EqualFold(name, "ISOS") {
		return true
	}
	return strings.HasSuffix(strings.ToLower(name), "-isos")
}

func die(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "FATAL: "+format+"\n", args...)
	os.Exit(1)
}

func boolStr(b bool, yes, no string) string {
	if b {
		return yes
	}
	return no
}

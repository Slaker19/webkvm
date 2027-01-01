package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webkvm/internal/appliances"
)

func TestZimaInstallerMedia(t *testing.T) {
	if appliances.ValidateSourceURL(appliances.ZimaURL) != nil || appliances.ValidateSourceURL(appliances.ZimaURL+".other") == nil {
		t.Fatal("allow only the pinned ZimaOS release")
	}
	dir := t.TempDir()
	iso := filepath.Join(dir, "installer.iso")
	if err := os.WriteFile(iso, []byte("truncated"), 0600); err != nil {
		t.Fatal(err)
	}
	if verifyInstallerISO(iso, appliances.Installers["zimaos"]) == nil {
		t.Fatal("truncated installer accepted")
	}
	link := filepath.Join(dir, "link.iso")
	if err := os.Symlink(iso, link); err != nil {
		t.Fatal(err)
	}
	if verifyInstallerISO(link, appliances.Installers["zimaos"]) == nil {
		t.Fatal("symlink accepted")
	}
	for _, app := range appliances.Defaults {
		if app.ID != "zimaos" {
			continue
		}
		if app.Format != "iso" || app.URL != appliances.ZimaURL || app.SizeBytes != appliances.ZimaBytes || app.DiskGB < 32 || app.RAMMB < 4096 || app.VCPUs < 2 || app.CloudInitSupported || app.IsHelperScript {
			t.Fatal("wrong ZimaOS installer defaults")
		}
		return
	}
	t.Fatal("missing ZimaOS entry")
}

// An installer written to the VM's only disk leaves nowhere to install, so
// every ISO in the catalog must go through the pinned installer path.
func TestInstallerCatalogEntries(t *testing.T) {
	seen := 0
	for _, app := range appliances.Defaults {
		inst, pinned := appliances.Installers[app.ID]
		isISO := strings.Contains(app.URL, ".iso")
		if isISO != pinned || (app.Format == "iso") != pinned {
			t.Errorf("%s: iso=%v format=%q pinned=%v", app.ID, isISO, app.Format, pinned)
		}
		if !pinned {
			continue
		}
		seen++
		if app.URL != inst.URL || app.SizeBytes != inst.Bytes || len(inst.SHA256) != 64 || filepath.Ext(inst.FileName()) != ".iso" ||
			app.VCPUs < inst.MinVCPUs || app.RAMMB < inst.MinRAMMB || app.DiskGB < inst.MinDiskGB || app.Compression != "none" {
			t.Errorf("%s: entry and installer disagree", app.ID)
		}
	}
	if seen != len(appliances.Installers) {
		t.Errorf("%d installers in the catalog, want %d", seen, len(appliances.Installers))
	}
}

// Exercise the same downloader and integrity checks as prepareInstaller.
// Opt in explicitly because the uncompressed ISO is over 800 MiB.
func TestPfSenseInstallerDownload(t *testing.T) {
	if os.Getenv("CHECK_PFSENSE_ISO") != "1" {
		t.Skip("set CHECK_PFSENSE_ISO=1 to download the pfSense installer")
	}
	inst := appliances.Installers["pfsense-ce"]
	path := filepath.Join(t.TempDir(), inst.FileName())
	if _, err := secureDownloadWithProgress("test-pfsense", inst.URL, path, 8*time.Minute, inst.Bytes); err != nil {
		t.Fatal(err)
	}
	if err := verifyInstallerISO(path, inst); err != nil {
		t.Fatal(err)
	}
}

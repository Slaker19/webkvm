package api

import (
	"os"
	"path/filepath"
	"testing"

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
	if verifyZimaISO(iso) == nil {
		t.Fatal("truncated installer accepted")
	}
	link := filepath.Join(dir, "link.iso")
	if err := os.Symlink(iso, link); err != nil {
		t.Fatal(err)
	}
	if verifyZimaISO(link) == nil {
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

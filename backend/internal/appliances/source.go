package appliances

import (
	"fmt"
	"net/url"
	"strings"
)

// officialHosts is the whitelist of domains from which an appliance disk
// image may be downloaded. Only these are accepted when an admin creates
// or edits an appliance, so a template can never be pointed at an
// arbitrary (possibly malicious) source. All entries are official project
// mirrors / release channels.
var officialHosts = map[string]bool{
	"cloud-images.ubuntu.com":          true,
	"cloud.debian.org":                 true,
	"dl.rockylinux.org":                true,
	"cloud.centos.org":                 true,
	"download.fedoraproject.org":       true,
	"dl.fedoraproject.org":             true,
	"geo.mirror.pkgbuild.com":          true,
	"download.freebsd.org":             true,
	"download.opensuse.org":            true,
	"dl-cdn.alpinelinux.org":           true,
	"mirror.opnsense.org":              true,
	"mirrors.bfsu.edu.cn":              true, // official OPNsense mirror
	"downloads.openwrt.org":            true,
	"repo.almalinux.org":               true, // official AlmaLinux Cloud images
	"stable.release.flatcar-linux.net": true, // official Flatcar Container Linux
	"beta.release.flatcar-linux.net":   true,
	"yum.oracle.com":                   true, // official Oracle Linux images
	"github.com":                       true, // Home Assistant, VyOS nightly releases
	"objects.githubusercontent.com":    true, // GitHub release asset host
	"downloads.vyos.io":                true,
	"images.linuxcontainers.org":       true,
	"nyifiles.pfsense.org":             true, // pfSense CE mirror
	"downloads.ipfire.org":             true, // IPFire releases
	"download.truenas.com":             true, // TrueNAS SCALE releases
	"sourceforge.net":                  true, // OpenMediaVault ISOs
	"atxfiles.netgate.com":             true, // pfSense CE official mirror
	"pkg.opnsense.org":                 true, // OPNsense releases
}

// ValidateSourceURL ensures u is an https URL hosted on an official
// source domain. It returns an error otherwise.
func ValidateSourceURL(u string) error {
	parsed, err := url.Parse(u)
	if err != nil {
		return fmt.Errorf("invalid URL: %v", err)
	}
	if parsed.Scheme != "https" {
		return fmt.Errorf("URL must use https")
	}
	host := strings.ToLower(parsed.Hostname())
	// Allow subdomains of official hosts only for a few known cases;
	// otherwise require an exact host match.
	if officialHosts[host] {
		// github.com release asset redirection is fine, but only for the
		// Home Assistant operating-system repo.
		if host == "github.com" {
			// Release channels of projects that only publish via GitHub.
			if u == ZimaURL || strings.HasPrefix(parsed.Path, "/home-assistant/operating-system/") ||
				strings.HasPrefix(parsed.Path, "/vyos/vyos-nightly-build/") {
				return nil
			}
			return fmt.Errorf("URL host %q is not an official source for this path", host)
		}
		return nil
	}

	return fmt.Errorf("URL host %q is not an official source", host)
}

// ValidateLinkURL checks a URL that the UI renders as a clickable link (such
// as documentation_url). Empty is fine; otherwise it must be an absolute
// http(s) URL with a host, so a stored javascript:/data: value can never
// become an href.
func ValidateLinkURL(u string) error {
	if strings.TrimSpace(u) == "" {
		return nil
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return fmt.Errorf("invalid URL: %v", err)
	}
	if s := strings.ToLower(parsed.Scheme); s != "http" && s != "https" {
		return fmt.Errorf("link URL must use http or https")
	}
	if parsed.Hostname() == "" {
		return fmt.Errorf("link URL must include a host")
	}
	return nil
}

// The archive is not a trusted disk host. Only the built-in ISO path
// verifies the pinned size and digest before attaching the media.
func validateCatalogSource(id string, builtin bool, a Appliance) error {
	if builtin && id == "pfsense-ce" && a.Format == "iso" && a.URL == pfSenseURL && a.Compression == "none" && a.BaseImageID == "" {
		return nil
	}
	return ValidateSourceURL(a.URL)
}

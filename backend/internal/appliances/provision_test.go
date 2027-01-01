package appliances

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltInProvisionChecks(t *testing.T) {
	for _, a := range Defaults {
		if !a.IsHelperScript {
			continue
		}
		script := provisionScripts[a.ID]
		if a.ID == "docker-ce" {
			if !strings.Contains(script, "docker info >/dev/null") {
				t.Error("missing Docker daemon check")
			}
			continue
		}
		if a.ID == "n8n" {
			if !strings.Contains(script, "http://127.0.0.1:5678/healthz") || !strings.Contains(script, "seq 1 200") {
				t.Error("n8n needs a bounded health loop that also retries HTTP 404 during migrations")
			}
			continue
		}
		scheme := "http"
		if a.ID == "portainer-ce" {
			scheme = "https"
		}
		url := fmt.Sprintf("%s://127.0.0.1:%d%s", scheme, a.Port, a.WebPath)
		if !strings.HasPrefix(a.WebPath, "/") || !strings.Contains(script, url) || !strings.Contains(script, "--retry-max-time 600") {
			t.Errorf("%s missing bounded local check for %s", a.ID, url)
		}
	}
}

func TestDockerInstallUsesSignedAPT(t *testing.T) {
	if !strings.Contains(installDockerCE, "signed-by=/etc/apt/keyrings/docker.asc") ||
		!strings.Contains(installDockerCE, "9DC858229FC7DD38854AE2D88D81803C0EBFCD88") {
		t.Fatal("Docker packages must use the authenticated APT repository and pinned key")
	}
	for id, script := range provisionScripts {
		if strings.Contains(script, "get.docker.com") || strings.Contains(script, "curl -fsSL https://get.docker.com | sh") {
			t.Errorf("%s executes a remote shell script as root", id)
		}
	}
}

func TestNestedDockerRuntime(t *testing.T) {
	for _, id := range []string{"docker-ce", "vaultwarden", "portainer-ce", "beszel", "pihole", "uptime-kuma", "nginx-proxy-manager", "n8n", "stirling-pdf"} {
		script := provisionScripts[id]
		if strings.Count(script, nestedDockerRuntime) != 1 || strings.Index(script, nestedDockerRuntime) < strings.Index(script, "systemctl enable --now docker") {
			t.Errorf("%s missing nested runtime setup after Docker installation", id)
		}
	}
}

func TestZimaUsesRuncInsteadOfDeadlockingCrun(t *testing.T) {
	if got := ProvisionForHost(nestedDockerRuntime, true); got != "" {
		t.Fatalf("ZimaOS must keep Docker's default runc, got %q", got)
	}
	if got := ProvisionForHost(nestedDockerRuntime, false); got != nestedDockerRuntime {
		t.Fatal("other hosts must retain the crun AppArmor workaround")
	}
}

func TestAppImageUpgrade(t *testing.T) {
	for _, id := range []string{"moodle", "odoo"} {
		for _, custom := range []bool{false, true} {
			path := filepath.Join(t.TempDir(), "appliances.json")
			writeStoreFile(t, path, 3, []Appliance{{ID: id, Builtin: true, Customized: custom, BaseImage: "images:ubuntu/26.04", BaseImageID: "ubuntu-26.04"}})
			a, _ := NewStore(path).Get(id)
			version := "24.04"
			if custom {
				version = "26.04"
			}
			if a.BaseImage != "images:ubuntu/"+version || a.BaseImageID != "ubuntu-"+version {
				t.Errorf("%s customized=%v got %s %s", id, custom, a.BaseImage, a.BaseImageID)
			}
		}
	}
}

func TestWireGuardChecksInterfaceBeforeHTTP(t *testing.T) {
	script := provisionScripts["wireguard-easy"]
	wg := strings.Index(script, "wg show wg0 listen-port")
	if !strings.Contains(script, "/proc/net/ip6_tables_names") || !strings.Contains(script, "DISABLE_IPV6=${WG_DISABLE_IPV6}") || wg < 0 || wg >= strings.Index(script, "http://127.0.0.1:51821/") {
		t.Fatal("WireGuard must handle IPv4-only LXC and verify its UDP listener before the web UI")
	}
}

func TestOfficialGHCRMirrors(t *testing.T) {
	for id, image := range map[string]string{
		"uptime-kuma": "image: ghcr.io/louislam/uptime-kuma:2",
		"vaultwarden": "ghcr.io/dani-garcia/vaultwarden:latest",
	} {
		if !strings.Contains(provisionScripts[id], image) {
			t.Errorf("%s missing official GHCR image %q", id, image)
		}
	}
}

func TestStirlingPDFUsesOfficialRegistryAndLogin(t *testing.T) {
	script := provisionScripts["stirling-pdf"]
	for _, want := range []string{"image: ghcr.io/stirling-tools/stirling-pdf:latest", "SECURITY_ENABLELOGIN=true", "SECURITY_INITIALLOGIN_PASSWORD=${STIRLING_PASS}", "export STIRLING_PASS="} {
		if !strings.Contains(script, want) {
			t.Errorf("Stirling-PDF missing %q", want)
		}
	}
	if strings.Contains(script, "DOCKER_ENABLE_SECURITY=false") {
		t.Fatal("Stirling-PDF must not expose unauthenticated PDF editing")
	}
}

func TestComposePasswordsAreExported(t *testing.T) {
	for id, variable := range map[string]string{
		"pihole": "PIHOLE_PASS", "wireguard-easy": "WG_PASS", "openvpn-ui": "OVPN_PASS", "stirling-pdf": "STIRLING_PASS",
	} {
		if !strings.Contains(provisionScripts[id], "export "+variable+"=") {
			t.Errorf("%s leaves %s empty in docker compose", id, variable)
		}
	}
}

func TestBeszelAgentRequiresRealPairing(t *testing.T) {
	script := provisionScripts["beszel"]
	if strings.Contains(script, "beszel-agent:") || !strings.Contains(script, "Add System") {
		t.Fatal("do not start an unpaired Beszel agent; pair it through the hub UI")
	}
}

func TestN8NDataDirectory(t *testing.T) {
	script := provisionScripts["n8n"]
	setup := strings.Index(script, "install -d -m 700 -o 1000 -g 1000 /opt/n8n/data")
	if setup < 0 || setup > strings.Index(script, "docker compose up") || !strings.Contains(script, "N8N_WEBHOOK_URL=http://$VMIP:5678/") {
		t.Fatal("n8n needs a writable private data directory and a guest webhook address")
	}
	if !strings.Contains(script, "image: ghcr.io/n8n-io/n8n:2.50.6") {
		t.Fatal("n8n must use its pinned official GHCR image")
	}
}

// Ubuntu, Docker and one image do not fit in the 4 to 8 GB that these apps
// need by themselves: Uptime Kuma ran out of space while pulling at 6 GB.
// With 512 MB of RAM WireGuard Easy never finished: the guest kept evicting
// and re-reading its own code, 800 GB of disk reads in a quarter of an hour.
func TestDockerAppsHaveRoomInAVM(t *testing.T) {
	for _, app := range Defaults {
		if strings.Contains(provisionScripts[app.ID], "docker-ce-cli") && (app.DiskGB < 10 || app.RAMMB < 1024) {
			t.Errorf("%s: %d GB disk and %d MB RAM are too small for a VM with Docker", app.ID, app.DiskGB, app.RAMMB)
		}
	}
}

// The nano image of OPNsense only boots with BIOS, and router images hand
// out addresses on their own. Both must survive an admin edit.
func TestRouterImagesKeepFirmwareAndDHCPFlag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "appliances.json")
	s := NewStore(path)
	a, _ := s.Get("opnsense")
	if a.Firmware != "seabios" || !a.DHCPServer {
		t.Fatalf("opnsense firmware=%q dhcp=%v", a.Firmware, a.DHCPServer)
	}
	a.Firmware, a.DHCPServer, a.RAMMB = "", false, 2048
	if err := s.Update("opnsense", a); err != nil {
		t.Fatal(err)
	}
	for _, st := range []*Store{s, NewStore(path)} {
		if a, _ = st.Get("opnsense"); a.Firmware != "seabios" || !a.DHCPServer || a.RAMMB != 2048 {
			t.Fatalf("after edit: firmware=%q dhcp=%v ram=%d", a.Firmware, a.DHCPServer, a.RAMMB)
		}
	}
	for _, id := range []string{"openwrt-25.12", "pfsense-ce"} {
		if a, _ := s.Get(id); !a.DHCPServer {
			t.Errorf("%s must be marked as DHCP server", id)
		}
	}
}

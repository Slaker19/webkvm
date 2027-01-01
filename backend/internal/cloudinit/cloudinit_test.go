package cloudinit

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestBuildUserDataSudoRequiresPasswordByDefault(t *testing.T) {
	data := BuildUserData(Config{User: "deploy", Password: "secret1"})
	if !strings.Contains(data, "    sudo: ALL=(ALL) ALL\n") || strings.Contains(data, "NOPASSWD") {
		t.Fatal("expected a password-required sudo rule for the provisioned user")
	}
}

func TestBuildUserDataSudoNoPasswordOptIn(t *testing.T) {
	data := BuildUserData(Config{User: "deploy", Password: "secret1", SudoNoPassword: true})
	if !strings.Contains(data, "    sudo: ALL=(ALL) NOPASSWD:ALL\n") || strings.Contains(data, "    sudo: ALL=(ALL) ALL\n") {
		t.Fatal("expected passwordless sudo after explicit opt-in")
	}
}

func TestValidate(t *testing.T) {
	valid := []Config{
		{User: "webkvm", Password: "secret1", Hostname: "vm1"},
		{User: "deploy_user", Password: "secret1", SSHKey: "ssh-rsa AAAA test"},
		{Hostname: "my-host.local"},
		{SSHKey: "ssh-ed25519 AAAAx3zaC1yc2EAAA test"},
		// v1.4 Fase 4.1: root-only — password without a dedicated user.
		{Password: "secret1", Hostname: "ct1"},
		{Password: "secret1"},
		{User: "webkvm", Password: strings.Repeat("x", 64)},
		{User: "webkvm", Password: strings.Repeat("🔑", 64)},
	}
	for i, c := range valid {
		if err := c.Validate(); err != nil {
			t.Errorf("case %d: unexpected error: %v", i, err)
		}
	}
	invalid := []Config{
		{},                                  // empty
		{User: "Bad Name!"},                 // bad user
		{User: "admin"},                     // collides with a system group
		{User: "deploy_user"},               // user without password (password required)
		{User: "webkvm", Password: "12345"}, // password too short
		{User: "webkvm", Password: strings.Repeat("x", 65)}, // password too long
		{Hostname: "../evil"},                               // bad hostname
		{SSHKey: "garbage key"},                             // not a key
		{SSHKey: "ssh-ed25519 AA\nBB"},                      // multiline / newline injection
	}
	for i, c := range invalid {
		if err := c.Validate(); err == nil {
			t.Errorf("case %d: expected error, got none for %+v", i, c)
		}
	}
}

func TestYamlSingleQuote(t *testing.T) {
	if got := yamlSingleQuote("it's"); got != "'it''s'" {
		t.Fatalf("expected doubled single quote, got %s", got)
	}
}

func TestBuildUserDataProvisionScript(t *testing.T) {
	cfg := Config{
		User:            "webkvm",
		Password:        "secret1",
		ProvisionScript: "#!/bin/bash\napt-get install -y myapp\n",
	}
	ud := buildUserData(cfg)

	// The script must be embedded as base64 under write_files.
	if !strings.Contains(ud, "/usr/local/bin/webkvm-provision.sh") {
		t.Fatal("expected provision script path in user-data")
	}
	if !strings.Contains(ud, "!!binary |") {
		t.Fatal("expected base64 literal for the provision script")
	}
	// The base64-encoded script must be present.
	encoded := base64.StdEncoding.EncodeToString([]byte(cfg.ProvisionScript))
	if !strings.Contains(ud, encoded) {
		t.Fatal("expected base64-encoded provision script in user-data")
	}
	// The script must be executed on first boot via the logging runner.
	if !strings.Contains(ud, "/usr/local/bin/webkvm-run-provision") {
		t.Fatal("expected provision runner in user-data")
	}
	// The runner must record execution status and log output.
	if !strings.Contains(ud, "/run/webkvm-provision.status") {
		t.Fatal("expected provisioning status file in user-data")
	}
	if !strings.Contains(ud, "/var/log/webkvm-provision.log") {
		t.Fatal("expected provisioning log file in user-data")
	}

	// Without a script, no write_files/execution block should be emitted.
	plain := buildUserData(Config{User: "webkvm", Password: "secret1"})
	if strings.Contains(plain, "webkvm-provision.sh") {
		t.Fatal("provision script block should be absent when no script is set")
	}
}

// Regression test: buildUserData must emit exactly one top-level
// write_files: key. A second one (previously emitted unconditionally
// for the serial-console terminal hook, after the provisioning
// script's own write_files: block) is invalid YAML at the document
// level and silently drops one of the two lists when parsed, which
// used to make the provisioning script vanish whenever a VM combined
// ProvisionScript with the always-on terminal hook.
func TestBuildUserDataSingleWriteFilesBlock(t *testing.T) {
	cfg := Config{
		User:            "webkvm",
		Password:        "secret1",
		ProvisionScript: "#!/bin/bash\necho hi\n",
	}
	ud := buildUserData(cfg)

	count := strings.Count(ud, "write_files:")
	if count != 1 {
		t.Fatalf("expected exactly 1 top-level write_files: key, got %d in:\n%s", count, ud)
	}
	if !strings.Contains(ud, "/usr/local/bin/webkvm-provision.sh") {
		t.Fatal("expected provision script entry under the single write_files: block")
	}
	if !strings.Contains(ud, "/etc/profile.d/zz-webkvm-term.sh") {
		t.Fatal("expected terminal-hook entry under the single write_files: block")
	}
}

// v1.4 Fase 4.1: a password without a dedicated user must be applied to
// root (users: - name: root ... lock_passwd: false).
func TestBuildUserDataRootPassword(t *testing.T) {
	ud := buildUserData(Config{Password: "secret1", Hostname: "ct1"})
	if !strings.Contains(ud, "  - name: root\n") {
		t.Fatalf("expected root user block, got:\n%s", ud)
	}
	if !strings.Contains(ud, "lock_passwd: false") {
		t.Fatalf("expected lock_passwd: false for root, got:\n%s", ud)
	}
	if !strings.Contains(ud, "    hashed_passwd: $6$") {
		t.Fatalf("expected a $6$ crypt hash for the root password, got:\n%s", ud)
	}
	if ud := buildUserData(Config{User: "webkvm", Password: "secret1"}); !strings.Contains(ud, "    hashed_passwd: $6$") {
		t.Fatalf("cloud-init does not change the password of an existing user with passwd:\n%s", ud)
	}
	if strings.Contains(ud, "- name: webkvm") {
		t.Fatal("must not create a dedicated user in root-only mode")
	}
}

// v1.4 Fase 4.1: SkipGuestAgent removes the qemu-guest-agent package and
// its systemd enable step (containers have no guest agent).
func TestBuildUserDataSkipGuestAgent(t *testing.T) {
	ud := buildUserData(Config{User: "webkvm", Password: "secret1", SkipGuestAgent: true})
	if strings.Contains(ud, "qemu-guest-agent") {
		t.Fatalf("SkipGuestAgent still references qemu-guest-agent:\n%s", ud)
	}
	with := buildUserData(Config{User: "webkvm", Password: "secret1"})
	if !strings.Contains(with, "qemu-guest-agent") {
		t.Fatal("default config must keep installing the guest agent")
	}
}

func TestBuildUserDataMultiDistroGuestAgent(t *testing.T) {
	ud := buildUserData(Config{User: "webkvm", Password: "secret1"})
	if !strings.Contains(ud, "groups: sudo,adm,wheel") {
		t.Fatal("expected wheel group for Arch/RHEL/Fedora compatibility")
	}
	if !strings.Contains(ud, "pacman -Sy --noconfirm qemu-guest-agent") {
		t.Fatal("expected pacman installer fallback in runcmd for Arch Linux")
	}
	if !strings.Contains(ud, "apt-get install -y qemu-guest-agent") {
		t.Fatal("expected apt-get installer fallback in runcmd for Debian/Ubuntu")
	}
	if !strings.Contains(ud, "dnf install -y qemu-guest-agent") {
		t.Fatal("expected dnf installer fallback in runcmd for Fedora/RHEL")
	}
}

// The network configuration is all that the guest needs. Turning systemd-networkd
// on as well put two managers on the card of Fedora, which uses NetworkManager,
// and restarted the network in the middle of the first boot.
func TestUserDataLeavesTheNetworkAlone(t *testing.T) {
	ud := buildUserData(Config{User: "webkvm", Password: "secret1"})
	for _, no := range []string{"networkd", "NetworkManager", "/etc/systemd/network"} {
		if strings.Contains(ud, no) {
			t.Errorf("the user-data touches %s", no)
		}
	}
}

// TestBuildUserDataGuestAgentScriptIsValidShell is a regression test for
// F12-01: the qemu-guest-agent installer used to be embedded as a
// single-quoted multi-line YAML flow scalar inside
// `runcmd: [sh, -c, '...']`. YAML folds line breaks inside a quoted
// scalar into spaces, so cloud-init ran the script with every newline
// collapsed to a space — turning "then\n  if ..." into "then if ...",
// which is a bash syntax error ("syntax error near unexpected token
// `then'"). The guest agent was consequently never installed/started on
// ANY distro. This test extracts the actual script cloud-init would run
// (parsing the write_files `content: |` block, exactly like cloud-init's
// own block-scalar handling) and asserts `bash -n` accepts it — so a
// future regression to the old inline single-quoted form fails loudly
// instead of silently breaking the guest agent everywhere.
func TestBuildUserDataGuestAgentScriptIsValidShell(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	ud := buildUserData(Config{User: "webkvm", Password: "secret1"})

	const marker = "path: /usr/local/bin/webkvm-qga-installer.sh"
	idx := strings.Index(ud, marker)
	if idx < 0 {
		t.Fatal("expected write_files entry for webkvm-qga-installer.sh")
	}
	rest := ud[idx:]
	contentIdx := strings.Index(rest, "content: |")
	if contentIdx < 0 {
		t.Fatal("expected a block-scalar 'content: |' for webkvm-qga-installer.sh")
	}
	lines := strings.Split(rest[contentIdx:], "\n")[1:] // after "content: |"
	var script []string
	for _, line := range lines {
		if strings.HasPrefix(line, "      ") {
			script = append(script, strings.TrimPrefix(line, "      "))
			continue
		}
		break // dedent: end of the block scalar
	}
	if len(script) == 0 {
		t.Fatal("empty guest agent installer script extracted")
	}
	body := strings.Join(script, "\n")
	if !strings.Contains(body, "pacman") || !strings.Contains(body, "qemu-guest-agent") {
		t.Fatalf("extracted script looks wrong: %q", body)
	}

	tmp, err := os.CreateTemp(t.TempDir(), "qga-*.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.WriteString(body); err != nil {
		t.Fatal(err)
	}
	tmp.Close()

	out, err := exec.Command("bash", "-n", filepath.Clean(tmp.Name())).CombinedOutput()
	if err != nil {
		t.Fatalf("extracted guest-agent script is not valid bash: %v\n%s\n--- script ---\n%s", err, out, body)
	}
}

func TestGeneratePassword(t *testing.T) {
	length := 16
	pass1 := GeneratePassword(length)
	pass2 := GeneratePassword(length)

	// Check length
	if len(pass1) != length {
		t.Errorf("expected password length %d, got %d", length, len(pass1))
	}
	if len(pass2) != length {
		t.Errorf("expected password length %d, got %d", length, len(pass2))
	}

	// Check for randomness (very unlikely to generate the same password twice)
	if pass1 == pass2 {
		t.Errorf("expected consecutive generated passwords to be different, but both were %s", pass1)
	}

	// Check character set constraints
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	for _, char := range pass1 {
		if !strings.ContainsRune(charset, char) {
			t.Errorf("generated password contains invalid character: %c", char)
		}
	}
}

func TestBuildNetworkConfigStatic(t *testing.T) {
	cfg := Config{
		Networks: []NetworkConfig{
			{
				Interface: "eth0",
				IPv4:      "192.168.50.50/24",
				Gateway4:  "192.168.1.1",
				DNS:       []string{"1.1.1.1", "8.8.8.8"},
				Search:    []string{"lan"},
			},
		},
	}
	nc := buildNetworkConfig(cfg)
	if !strings.Contains(nc, "192.168.50.50/24") {
		t.Errorf("expected static IPv4 in network-config, got:\n%s", nc)
	}
	if !strings.Contains(nc, "gateway4: '192.168.1.1'") {
		t.Errorf("expected gateway4 in network-config, got:\n%s", nc)
	}
	if !strings.Contains(nc, "1.1.1.1") {
		t.Errorf("expected DNS in network-config, got:\n%s", nc)
	}
}

// The panel calls the first card eth0, and most guests call it enp1s0: only its
// MAC address says which one gets the fixed address.
func TestStaticAddressGoesToTheCard(t *testing.T) {
	cfg := Config{
		User: "webkvm", Password: "secret1",
		MACs:     []string{"52:54:00:00:00:01", "52:54:00:00:00:02"},
		Networks: []NetworkConfig{{Interface: "eth1", IPv4: "192.168.50.50/24"}, {Interface: "ens9", IPv4: "192.168.60.50/24"}},
	}
	nc := buildNetworkConfig(cfg)
	if !strings.Contains(nc, "  eth1:\n    match:\n      macaddress: '52:54:00:00:00:02'\n    set-name: eth1\n") {
		t.Errorf("eth1 is not matched by its address:\n%s", nc)
	}
	if !strings.Contains(nc, "  ens9:\n    match:\n      name: 'ens9'\n") {
		t.Errorf("a card with the name that the guest uses has to keep it:\n%s", nc)
	}
}

// Alpine takes no name servers from its interfaces file.
func TestStaticNameserversReachAlpine(t *testing.T) {
	cfg := Config{User: "webkvm", Password: "secret1", Networks: []NetworkConfig{
		{Interface: "eth0", IPv4: "192.168.50.50/24", DNS: []string{"1.1.1.1", " 9.9.9.9 ", "1.1.1.1", "$(id)"}},
	}}
	ud := buildUserData(cfg)
	if !strings.Contains(ud, `printf "nameserver %s\n" 1.1.1.1 9.9.9.9 > /etc/resolv.conf`) {
		t.Errorf("the name servers are missing:\n%s", ud)
	}
	if strings.Count(ud, "bootcmd:") != 1 || strings.Contains(ud, "$(id)") {
		t.Errorf("unexpected user-data:\n%s", ud)
	}
	cfg.KeepNetwork = true
	if strings.Contains(buildUserData(cfg), "resolv.conf") {
		t.Error("the network of the guest must not be touched")
	}
}

// With only optional cards, Debian 12 and Arch wait two minutes on each boot.
func TestBootWaitsForTheFirstCardOnly(t *testing.T) {
	type cards struct {
		Ethernets map[string]struct {
			Match    struct{ Name string }
			Optional bool
		}
	}
	var got cards
	if err := yaml.Unmarshal([]byte(buildNetworkConfig(Config{})), &got); err != nil {
		t.Fatal(err)
	}
	for name, optional := range map[string]bool{"eth0": false, "first-en": false, "other-en": true, "other-vi": true} {
		if c, ok := got.Ethernets[name]; !ok || c.Optional != optional {
			t.Errorf("%s: found %v, optional %v", name, ok, c.Optional)
		}
	}
	if nc := buildNetworkConfig(Config{Networks: []NetworkConfig{{Interface: "eth0", IPv4: "10.0.0.5/24"}}}); strings.Contains(nc, "optional") {
		t.Errorf("a card with a fixed address is optional:\n%s", nc)
	}
}

// Alpine takes the key as the name of the card.
func TestDefaultNetworkNamesEth0(t *testing.T) {
	if nc := buildNetworkConfig(Config{}); !strings.Contains(nc, "ethernets:\n  eth0:\n    match:\n      name: 'eth*'\n    dhcp4: true\n    dhcp-identifier: mac\n") {
		t.Errorf("eth0 is not configured by its name:\n%s", nc)
	}
}

func TestUserCanLogInWithoutBash(t *testing.T) {
	if ud := buildUserData(Config{User: "webkvm", Password: "secret1"}); !strings.Contains(ud, "apk add -U bash sudo") {
		t.Errorf("Alpine is left without bash and sudo:\n%s", ud)
	}
	if ud := buildUserData(Config{Hostname: "vm"}); strings.Contains(ud, "apk add -U") {
		t.Errorf("no user, nothing to install:\n%s", ud)
	}
}

func TestSudoTakesThePasswordOfTheUser(t *testing.T) {
	ud := buildUserData(Config{User: "ana", Password: "secret1"})
	if !strings.Contains(ud, "echo 'Defaults:ana !targetpw' > /etc/sudoers.d/91-webkvm") {
		t.Errorf("openSUSE asks for the password of root:\n%s", ud)
	}
}

func TestSSHTakesThePasswordOnlyWithoutAKey(t *testing.T) {
	cfg := Config{User: "webkvm", Password: "secret1"}
	if !strings.Contains(buildUserData(cfg), "\nssh_pwauth: true\n") {
		t.Error("without a key, SSH must take the password")
	}
	cfg.SSHKey = "ssh-ed25519 AAAA someone@example"
	if strings.Contains(buildUserData(cfg), "ssh_pwauth") {
		t.Error("with a key, SSH must take nothing else")
	}
}

func TestKeepNetworkLeavesTheGuestAlone(t *testing.T) {
	cfg := Config{User: "webkvm", Password: "secret1", KeepNetwork: true}
	if nc := buildNetworkConfig(cfg); nc != "config: disabled\n" {
		t.Errorf("network-config = %q", nc)
	}
	if ud := buildUserData(cfg); strings.Contains(ud, "networkd") {
		t.Errorf("the network of the guest must not be touched:\n%s", ud)
	}
}

func TestValidateNetworkConfig(t *testing.T) {
	// Valid network config
	validCfg := Config{
		User:     "webkvm",
		Password: "password123",
		Networks: []NetworkConfig{
			{
				Interface: "eth0",
				IPv4:      "192.168.1.100/24",
				Gateway4:  "192.168.1.1",
				DNS:       []string{"1.1.1.1", "8.8.8.8"},
			},
		},
	}
	if err := validCfg.Validate(); err != nil {
		t.Errorf("expected valid config, got error: %v", err)
	}

	// Invalid IPv4 CIDR
	invalidCIDR := validCfg
	invalidCIDR.Networks = []NetworkConfig{{IPv4: "192.168.50.500/24"}}
	if err := invalidCIDR.Validate(); err == nil {
		t.Error("expected error for invalid IPv4 CIDR, got nil")
	}

	// Invalid Gateway4
	invalidGW := validCfg
	invalidGW.Networks = []NetworkConfig{{Gateway4: "192.168.50.500"}}
	if err := invalidGW.Validate(); err == nil {
		t.Error("expected error for invalid Gateway4, got nil")
	}

	// Invalid DNS
	invalidDNS := validCfg
	invalidDNS.Networks = []NetworkConfig{{DNS: []string{"invalid-dns-ip"}}}
	if err := invalidDNS.Validate(); err == nil {
		t.Error("expected error for invalid DNS, got nil")
	}

	// Invalid Interface Name
	invalidIface := validCfg
	invalidIface.Networks = []NetworkConfig{{Interface: "eth0;rm -rf /"}}
	if err := invalidIface.Validate(); err == nil {
		t.Error("expected error for invalid interface name, got nil")
	}
}

func TestFreeBSDUserData(t *testing.T) {
	doc := BuildUserData(Config{User: "ana", Password: "una-clave-larga", SSHKey: "ssh-ed25519 AAAA x", SudoNoPassword: true, FreeBSD: true})
	var got struct {
		Users []struct {
			Name   string
			Passwd string
			Shell  string
			Sudo   string
			Keys   []string `yaml:"ssh_authorized_keys"`
		}
		Packages []string
		Runcmd   []any
	}
	if err := yaml.Unmarshal([]byte(doc), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Users) != 1 || got.Users[0].Shell != "/bin/sh" || !strings.HasPrefix(got.Users[0].Passwd, "$6$") || len(got.Users[0].Keys) != 1 || got.Users[0].Sudo != "ALL=(ALL) NOPASSWD:ALL" {
		t.Fatalf("user = %+v", got.Users)
	}
	if !slices.Contains(got.Packages, "sudo") || !slices.Contains(got.Packages, "qemu-guest-agent") {
		t.Fatalf("packages = %v", got.Packages)
	}
	for _, c := range got.Runcmd {
		if _, ok := c.(string); !ok {
			t.Fatalf("nuageinit only runs strings, got %T", c)
		}
	}
	root := BuildUserData(Config{Password: "una-clave-larga", FreeBSD: true})
	if !strings.Contains(root, "chpasswd:") || strings.Contains(root, "users:\n  - name: root\n    passwd") {
		t.Fatalf("root password must go through chpasswd:\n%s", root)
	}
}

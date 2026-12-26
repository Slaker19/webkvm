package cloudinit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Snippet is a reusable Cloud-Init template snippet.
type Snippet struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Description    string    `json:"description,omitempty"`
	Category       string    `json:"category,omitempty"` // containers, kubernetes, security, monitoring, networking, web, devops
	Type           string    `json:"type"`               // user-data | meta-data | network-config
	Content        string    `json:"content"`
	IsPreset       bool      `json:"is_preset"`
	SudoNoPassword bool      `json:"-"`
	Owner          string    `json:"owner,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// TemplateVars supplies the values available to cloud-init placeholders.
type TemplateVars struct {
	VM struct {
		Name     string
		Hostname string
		User     string
		IP       string
		Gateway  string
		SSHKey   string
	}
	Host struct {
		Hostname string
		DNS      string
	}
	Extra map[string]interface{}
}

// SnippetStore manages custom and preset Cloud-Init snippets.
type SnippetStore struct {
	mu       sync.RWMutex
	path     string
	snippets map[string]Snippet
}

// Built-in production presets.
var builtInPresets = []Snippet{
	{
		ID:          "preset-docker",
		Name:        "Docker CE & Compose Ready",
		Description: "Ubuntu and Debian. Installs Docker Engine and the Docker Compose plugin from Docker's APT repository on first boot.",
		Category:    "containers",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# Docker CE & Compose Deployment
package_update: true
packages:
  - apt-transport-https
  - ca-certificates
  - curl
  - gnupg
  - lsb-release

runcmd:
  - install -m 0755 -d /etc/apt/keyrings
  - curl -fsSL "https://download.docker.com/linux/$(. /etc/os-release && echo "$ID")/gpg" -o /etc/apt/keyrings/docker.asc
  - chmod a+r /etc/apt/keyrings/docker.asc
  - echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/$(. /etc/os-release && echo "$ID") $(. /etc/os-release && echo "$VERSION_CODENAME") stable" > /etc/apt/sources.list.d/docker.list
  - apt-get update
  - apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
  - systemctl enable --now docker
  - usermod -aG docker {{ .VM.User }}
`,
	},
	{
		ID:          "preset-k3s",
		Name:        "K3s Lightweight Kubernetes",
		Description: "Installs single-node K3s cluster runtime with embedded containerd and kubeconfig export.",
		Category:    "kubernetes",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# K3s Lightweight Kubernetes Cluster
package_update: true
packages:
  - curl
  - ca-certificates

runcmd:
  - curl -sfL https://get.k3s.io | sh -s - --disable traefik --write-kubeconfig-mode 644
  - install -d -o {{ .VM.User }} -m 0700 ~{{ .VM.User }}/.kube
  - install -o {{ .VM.User }} -m 0600 /etc/rancher/k3s/k3s.yaml ~{{ .VM.User }}/.kube/config
`,
	},
	{
		ID:          "preset-k8s",
		Name:        "Kubernetes Node (Containerd)",
		Description: "Configures kernel modules, sysctl for bridging, and installs containerd runtime.",
		Category:    "kubernetes",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# Kubernetes Node Prerequisites
bootcmd:
  - swapoff -a
  - sed -i '/ swap / s/^\(.*\)$/#\1/g' /etc/fstab

write_files:
  - path: /etc/modules-load.d/k8s.conf
    content: |
      overlay
      br_netfilter
  - path: /etc/sysctl.d/k8s.conf
    content: |
      net.bridge.bridge-nf-call-iptables  = 1
      net.bridge.bridge-nf-call-ip6tables = 1
      net.ipv4.ip_forward                 = 1

package_update: true
packages:
  - containerd
  - apt-transport-https
  - curl

runcmd:
  - modprobe overlay
  - modprobe br_netfilter
  - sysctl --system
  - mkdir -p /etc/containerd && containerd config default > /etc/containerd/config.toml
  - sed -i 's/SystemdCgroup = false/SystemdCgroup = true/' /etc/containerd/config.toml
  - systemctl restart containerd
`,
	},
	{
		ID:          "preset-hardened",
		Name:        "Linux Security Hardened",
		Description: "Disables SSH password auth, sets up UFW and installs Fail2ban. Give an SSH key: without one, only the console is left.",
		Category:    "security",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# Linux Hardening Policy
package_update: true
packages:
  - fail2ban
  - ufw

ssh_pwauth: false

# sshd keeps the first value that it reads, so the name has to sort first.
write_files:
  - path: /etc/ssh/sshd_config.d/00-hardened.conf
    content: |
      PasswordAuthentication no
      PermitRootLogin no
      X11Forwarding no
      MaxAuthTries 3

runcmd:
  - systemctl restart ssh || systemctl restart sshd
  - ufw default deny incoming
  - ufw default allow outgoing
  - ufw allow 22/tcp
  - ufw --force enable
  - systemctl enable --now fail2ban
`,
	},
	{
		ID:          "preset-tailscale",
		Name:        "Tailscale Mesh VPN Node",
		Description: "Installs Tailscale client and enables IPv4/IPv6 packet forwarding for exit nodes.",
		Category:    "networking",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# Tailscale Mesh VPN Node
write_files:
  - path: /etc/sysctl.d/99-tailscale.conf
    content: |
      net.ipv4.ip_forward = 1
      net.ipv6.conf.all.forwarding = 1

package_update: true
packages:
  - curl
  - iptables

runcmd:
  - sysctl -p /etc/sysctl.d/99-tailscale.conf
  - curl -fsSL https://tailscale.com/install.sh | sh
  - systemctl enable --now tailscaled
`,
	},
	{
		ID:          "preset-wireguard",
		Name:        "WireGuard VPN Tools",
		Description: "Installs WireGuard kernel tools and enables IP forwarding.",
		Category:    "networking",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# WireGuard VPN Core
write_files:
  - path: /etc/sysctl.d/99-wireguard.conf
    content: |
      net.ipv4.ip_forward=1
      net.ipv6.conf.all.forwarding=1

package_update: true
packages:
  - wireguard
  - wireguard-tools

runcmd:
  - sysctl -p /etc/sysctl.d/99-wireguard.conf
`,
	},
	{
		ID:          "preset-qemu-agent",
		Name:        "QEMU Guest Agent & Auto-Grow",
		Description: "Ensures QEMU guest agent is running and disk partitions auto-expand to fill disk.",
		Category:    "devops",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# QEMU Guest Agent & Partition Growth
package_update: true
packages:
  - qemu-guest-agent
  - cloud-guest-utils
  - cloud-initramfs-growroot

growpart:
  mode: auto
  devices: ['/']
  ignore_growroot_disabled: false

# A container has no port for the agent, which would wait 90 seconds for it.
runcmd:
  - test ! -e /dev/virtio-ports/org.qemu.guest_agent.0 || systemctl enable --now qemu-guest-agent
`,
	},
	{
		ID:          "preset-node-exporter",
		Name:        "Prometheus Node Exporter",
		Description: "Installs and enables Prometheus node_exporter metrics daemon on port 9100.",
		Category:    "monitoring",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# Prometheus Node Exporter Daemon
package_update: true
packages:
  - prometheus-node-exporter

runcmd:
  - systemctl enable --now prometheus-node-exporter
`,
	},
	{
		ID:          "preset-beszel-agent",
		Name:        "Beszel Monitoring Agent",
		Description: "Downloads the installer of the Beszel agent. To finish, run: sudo install-beszel-agent -k 'KEY OF YOUR HUB'",
		Category:    "monitoring",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# Beszel Monitoring Agent
package_update: true
packages:
  - curl
  - tar

# The agent does not start without the key of the hub, which this cannot know.
runcmd:
  - curl -fsSL --retry 5 https://raw.githubusercontent.com/henrygd/beszel/main/supplemental/scripts/install-agent.sh -o /usr/local/sbin/install-beszel-agent
  - chmod 0755 /usr/local/sbin/install-beszel-agent
`,
	},
	{
		ID:          "preset-cockpit",
		Name:        "Cockpit Linux Web Admin",
		Description: "Installs Cockpit web-based graphical management console on port 9090.",
		Category:    "web",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# Cockpit Web Console
package_update: true
packages:
  - cockpit
  - cockpit-system

runcmd:
  - systemctl enable --now cockpit.socket
`,
	},
	{
		ID:          "preset-nginx",
		Name:        "Nginx Web Server",
		Description: "Installs Nginx HTTP/HTTPS server and enables default systemd service.",
		Category:    "web",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# Nginx Web Server Deployment
package_update: true
packages:
  - nginx
  - curl

write_files:
  - path: /var/www/html/index.html
    content: |
      <!DOCTYPE html>
      <html>
      <head><title>WebKVM Node {{ .VM.Hostname }}</title></head>
      <body style="font-family:sans-serif;text-align:center;padding:50px;">
        <h1>Welcome to {{ .VM.Hostname }}</h1>
        <p>Provisioned automatically by WebKVM Cloud-Init Studio.</p>
      </body>
      </html>
    permissions: '0644'

runcmd:
  - systemctl enable --now nginx
`,
	},
	{
		ID:          "preset-dev-tools",
		Name:        "Developer Essentials",
		Description: "Git, Build-essential, Htop, Tmux, Curl, Jq, and useful CLI utilities.",
		Category:    "devops",
		Type:        "user-data",
		IsPreset:    true,
		Content: `#cloud-config
# Developer Tools Essentials
package_update: true
packages:
  - build-essential
  - git
  - curl
  - wget
  - htop
  - tmux
  - jq
  - tree
  - zsh
`,
	},
	{
		ID:             "preset-ansible",
		Name:           "Ansible Automation Bootstrap",
		Description:    "Configures Python 3 for Ansible. Warning: the automation user can run any command as root without a password (NOPASSWD:ALL).",
		Category:       "devops",
		Type:           "user-data",
		IsPreset:       true,
		SudoNoPassword: true,
		Content: `#cloud-config
# Ansible Bootstrap
package_update: true
packages:
  - python3
  - python3-pip
  - python3-apt
  - sudo

write_files:
  - path: /etc/sudoers.d/automation
    content: "{{ .VM.User }} ALL=(ALL) NOPASSWD:ALL\n"
    permissions: "0440"
`,
	},
}

// NewSnippetStore initializes the snippet store in dataDir.
func NewSnippetStore(dataDir string) (*SnippetStore, error) {
	s := &SnippetStore{
		path:     filepath.Join(dataDir, "snippets.json"),
		snippets: make(map[string]Snippet),
	}
	// Load presets
	for _, p := range builtInPresets {
		p.CreatedAt = time.Unix(1726000000, 0).UTC()
		p.UpdatedAt = p.CreatedAt
		s.snippets[p.ID] = p
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *SnippetStore) load() error {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var custom []Snippet
	if err := json.Unmarshal(data, &custom); err != nil {
		return fmt.Errorf("parse snippets.json: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sn := range custom {
		if !sn.IsPreset {
			s.snippets[sn.ID] = sn
		}
	}
	return nil
}

func (s *SnippetStore) save() error {
	var custom []Snippet
	for _, sn := range s.snippets {
		if !sn.IsPreset {
			custom = append(custom, sn)
		}
	}
	data, err := json.MarshalIndent(custom, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// List returns all presets and custom snippets.
func (s *SnippetStore) List() []Snippet {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Snippet, 0, len(s.snippets))
	for _, sn := range s.snippets {
		out = append(out, sn)
	}
	return out
}

// Get returns a snippet by ID.
func (s *SnippetStore) Get(id string) (Snippet, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sn, ok := s.snippets[id]
	return sn, ok
}

func validateSnippetType(t string) error {
	switch t {
	case "user-data", "meta-data", "network-config":
		return nil
	default:
		return fmt.Errorf("invalid snippet type %q: must be one of user-data, meta-data, network-config", t)
	}
}

// Create registers a new custom snippet.
func (s *SnippetStore) Create(sn Snippet) (Snippet, error) {
	if sn.Name == "" {
		return Snippet{}, errors.New("snippet name is required")
	}
	if sn.Content == "" {
		return Snippet{}, errors.New("snippet content is required")
	}
	if sn.Type == "" {
		sn.Type = "user-data"
	} else if err := validateSnippetType(sn.Type); err != nil {
		return Snippet{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	if sn.ID == "" {
		// The clock can return the same timestamp for successive creates.
		for n := now.UnixNano(); ; n++ {
			sn.ID = fmt.Sprintf("snip-%d", n)
			if _, exists := s.snippets[sn.ID]; !exists {
				break
			}
		}
	} else if _, exists := s.snippets[sn.ID]; exists {
		return Snippet{}, fmt.Errorf("snippet ID %q already exists", sn.ID)
	}
	sn.IsPreset = false
	sn.CreatedAt = now
	sn.UpdatedAt = now
	s.snippets[sn.ID] = sn
	if err := s.save(); err != nil {
		delete(s.snippets, sn.ID)
		return Snippet{}, err
	}
	return sn, nil
}

// Update mutates an existing custom snippet (presets are immutable).
func (s *SnippetStore) Update(sn Snippet) (Snippet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, ok := s.snippets[sn.ID]
	if !ok {
		return Snippet{}, errors.New("snippet not found")
	}
	if existing.IsPreset {
		return Snippet{}, errors.New("cannot edit built-in preset snippets")
	}
	if sn.Name != "" {
		existing.Name = sn.Name
	}
	if sn.Description != "" {
		existing.Description = sn.Description
	}
	if sn.Content != "" {
		existing.Content = sn.Content
	}
	if sn.Type != "" {
		if err := validateSnippetType(sn.Type); err != nil {
			return Snippet{}, err
		}
		existing.Type = sn.Type
	}
	if existing.Owner == "" && sn.Owner != "" {
		existing.Owner = sn.Owner
	}
	existing.UpdatedAt = time.Now().UTC()
	s.snippets[sn.ID] = existing
	if err := s.save(); err != nil {
		return Snippet{}, err
	}
	return existing, nil
}

// Delete removes a custom snippet.
func (s *SnippetStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, ok := s.snippets[id]
	if !ok {
		return errors.New("snippet not found")
	}
	if existing.IsPreset {
		return errors.New("cannot delete built-in preset snippets")
	}
	delete(s.snippets, id)
	return s.save()
}

// MaxTemplateBytes caps both the source (including combined snippets) and the
// rendered result, matching the ordinary API request body limit.
const MaxTemplateBytes = 1 << 20

var extraPlaceholder = regexp.MustCompile(`^\.Extra(?:\.[\pL\p{Nd}_]+)+$`)

// ExpandTemplate substitutes scalar placeholders in a single pass. Inserted
// values are written verbatim and are never interpreted as template syntax.
func ExpandTemplate(content string, vars TemplateVars) (string, error) {
	if len(content) > MaxTemplateBytes {
		return "", errors.New("cloud-init template exceeds 1 MiB")
	}
	if !strings.Contains(content, "{{") {
		return content, nil
	}

	var out strings.Builder
	appendText := func(text string) error {
		if len(text) > MaxTemplateBytes-out.Len() {
			return errors.New("expanded cloud-init template exceeds 1 MiB")
		}
		out.WriteString(text)
		return nil
	}
	for {
		literal, rest, found := strings.Cut(content, "{{")
		if err := appendText(literal); err != nil {
			return "", err
		}
		if !found {
			return out.String(), nil
		}
		action, rest, closed := strings.Cut(rest, "}}")
		if !closed {
			return "", errors.New("unclosed cloud-init placeholder")
		}
		value, err := templateValue(strings.TrimSpace(action), &vars)
		if err != nil {
			return "", err
		}
		if err := appendText(value); err != nil {
			return "", err
		}
		content = rest
	}
}

func templateValue(field string, vars *TemplateVars) (string, error) {
	switch field {
	case ".VM.Name":
		return vars.VM.Name, nil
	case ".VM.Hostname":
		return vars.VM.Hostname, nil
	case ".VM.User":
		return vars.VM.User, nil
	case ".VM.IP":
		return vars.VM.IP, nil
	case ".VM.Gateway":
		return vars.VM.Gateway, nil
	case ".VM.SSHKey":
		return vars.VM.SSHKey, nil
	case ".Host.Hostname":
		return vars.Host.Hostname, nil
	case ".Host.DNS":
		return vars.Host.DNS, nil
	}
	if !extraPlaceholder.MatchString(field) {
		return "", errors.New("unsupported cloud-init placeholder (use direct VM, Host or Extra fields)")
	}

	var value any = vars.Extra
	for path := strings.TrimPrefix(field, ".Extra."); ; {
		key, rest, more := strings.Cut(path, ".")
		obj, ok := value.(map[string]any)
		if !ok {
			return "", errors.New("cloud-init Extra placeholder must select an object field")
		}
		value = obj[key]
		if value == nil {
			return "<no value>", nil
		}
		if !more {
			break
		}
		path = rest
	}

	// Extra comes from JSON. Accept scalar values only, without invoking
	// general formatting or walking arbitrary objects.
	switch v := value.(type) {
	case string:
		return v, nil
	case bool:
		return strconv.FormatBool(v), nil
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64), nil
	default:
		return "", errors.New("cloud-init Extra placeholder must select a scalar value")
	}
}

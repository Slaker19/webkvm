package cloudinit

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Flatcar has no cloud-init. Its Proxmox image reads an Ignition document from
// the user-data of the same CD, on the first boot only, and ignores anything
// that starts with #cloud-config.

type ignUser struct {
	Name         string   `json:"name"`
	PasswordHash string   `json:"passwordHash,omitempty"`
	SSHKeys      []string `json:"sshAuthorizedKeys,omitempty"`
	Groups       []string `json:"groups,omitempty"`
}

type ignFile struct {
	Path      string            `json:"path"`
	Mode      int               `json:"mode"`
	Overwrite bool              `json:"overwrite"`
	Contents  map[string]string `json:"contents"`
}

func ignitionFile(path string, mode int, text string) ignFile {
	return ignFile{Path: path, Mode: mode, Overwrite: true, Contents: map[string]string{
		"source": "data:;base64," + base64.StdEncoding.EncodeToString([]byte(text)),
	}}
}

// ignitionExtra returns the document that the operator wrote, if any. It can
// only replace ours: the snippets are cloud-config, which Flatcar ignores.
func (c Config) ignitionExtra() (string, error) {
	extra := c.extraUserData()
	if len(extra) == 0 {
		return "", nil
	}
	doc := strings.TrimSpace(extra[0])
	if len(extra) != 1 || !strings.HasPrefix(doc, "{") || !json.Valid([]byte(doc)) {
		return "", errors.New("cloud-init: Flatcar does not read cloud-config: the custom text must be one Ignition document (JSON)")
	}
	return doc + "\n", nil
}

func ignitionUserData(cfg Config) (string, error) {
	if doc, err := cfg.ignitionExtra(); err != nil || doc != "" {
		return doc, err
	}
	var users []ignUser
	var files []ignFile
	if cfg.User != "" || cfg.Password != "" || cfg.SSHKey != "" {
		u := ignUser{Name: cfg.User}
		if u.Name == "" {
			u.Name = "root"
		}
		if cfg.Password != "" {
			u.PasswordHash = cryptSHA512(cfg.Password, "")
		}
		if cfg.SSHKey != "" {
			u.SSHKeys = []string{cfg.SSHKey}
		}
		if cfg.User != "" {
			u.Groups = []string{"sudo", "docker"}
			rule := "ALL=(ALL) ALL"
			if cfg.SudoNoPassword {
				rule = "ALL=(ALL) NOPASSWD:ALL"
			}
			files = append(files, ignitionFile("/etc/sudoers.d/90-webkvm", 0o440, cfg.User+" "+rule+"\n"))
		}
		users = append(users, u)
	}
	if cfg.Hostname != "" {
		files = append(files, ignitionFile("/etc/hostname", 0o644, cfg.Hostname+"\n"))
	}
	for i, n := range cfg.Networks {
		if n.IPv4 == "" && n.IPv6 == "" {
			continue // DHCP is the default of the image
		}
		iface := n.Interface
		if iface == "" {
			iface = fmt.Sprintf("eth%d", i)
		}
		var b strings.Builder
		if mac := cfg.macOf(iface); mac != "" {
			fmt.Fprintf(&b, "[Match]\nMACAddress=%s\n\n[Network]\n", mac)
		} else {
			fmt.Fprintf(&b, "[Match]\nName=%s\n\n[Network]\n", iface)
		}
		for _, kv := range [][2]string{{"Address", n.IPv4}, {"Address", n.IPv6}, {"Gateway", n.Gateway4}, {"Gateway", n.Gateway6}} {
			if kv[1] != "" {
				fmt.Fprintf(&b, "%s=%s\n", kv[0], kv[1])
			}
		}
		for _, d := range n.DNS {
			fmt.Fprintf(&b, "DNS=%s\n", strings.TrimSpace(d))
		}
		if len(n.Search) > 0 {
			fmt.Fprintf(&b, "Domains=%s\n", strings.Join(n.Search, " "))
		}
		files = append(files, ignitionFile(fmt.Sprintf("/etc/systemd/network/10-webkvm-%d.network", i), 0o644, b.String()))
	}
	doc := map[string]any{"ignition": map[string]string{"version": "3.3.0"}}
	if len(users) > 0 {
		doc["passwd"] = map[string]any{"users": users}
	}
	if len(files) > 0 {
		doc["storage"] = map[string]any{"files": files}
	}
	out, err := json.Marshal(doc)
	return string(out) + "\n", err
}

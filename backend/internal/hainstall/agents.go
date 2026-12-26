package hainstall

import (
	"bytes"
	"embed"
	"log/slog"
	"os"
	"path/filepath"
)

// The same files as packaging/ocf, which the packages install.
//
//go:embed ocf/webkvm ocf/incus
var agents embed.FS

const agentDir = "/usr/lib/ocf/resource.d/webkvm"

// InstallAgents writes the resource agents of WebKVM where Pacemaker looks for
// them, if this node has the cluster packages. They do nothing until somebody
// creates a resource with them.
func (m *Manager) InstallAgents() {
	m.mu.Lock()
	installed, dir := m.status.State == StateInstalled, m.agentDir
	m.mu.Unlock()
	if !installed || dir == "" {
		return
	}
	if err := writeAgents(dir); err != nil {
		slog.Warn("ha_agents_not_installed", "dir", dir, "err", err)
	}
}

func writeAgents(dir string) error {
	if _, err := os.Stat(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, name := range []string{"webkvm", "incus"} {
		data, err := agents.ReadFile("ocf/" + name)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, name)
		if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, data) {
			continue
		}
		// Pacemaker may be running the old one.
		tmp := path + ".new"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			return err
		}
		if err := os.Chmod(tmp, 0o755); err != nil { // #nosec G302 -- Pacemaker runs it
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
	}
	return nil
}

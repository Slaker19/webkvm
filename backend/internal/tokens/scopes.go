package tokens

import (
	"fmt"
	"slices"
	"strings"
)

// Scopes a token can be limited to. A token without scopes, or with "*",
// has every permission of its owner.
const (
	ScopeAll     = "*"
	ScopeRead    = "read"
	ScopeMetrics = "metrics"
	ScopePower   = "power"
	ScopeVMs     = "vms"
	ScopeBackup  = "backup"
)

// Scopes lists the limited scopes.
func Scopes() []string {
	return []string{ScopeRead, ScopeMetrics, ScopePower, ScopeVMs, ScopeBackup}
}

// The tables below are the whole of what a limited token can do: a route that
// no scope names is refused, so a new route stays closed until someone lists
// it here. On purpose nowhere: consoles and guest commands, passwords, users,
// tokens, settings, audit, disk export, file downloads from backups, restores
// and anything that deletes a backup.
//
// "*" stands for exactly one path segment, a final "**" for any number.
var (
	everyScope = []string{"GET /api/auth/me"}

	metricsRules = []string{
		"GET /metrics", "GET /api/metrics/prometheus",
		"GET /api/host", "GET /api/host/stats", "GET /api/host/metrics",
		"GET /api/vms", "GET /api/vms/*/metrics", "GET /api/vms/*/metrics/history",
		"GET /api/alerts/active", "GET /api/alerts/incidents",
	}

	powerRules = []string{
		"GET /api/vms", "GET /api/vms/*",
		"POST /api/vms/*/start", "POST /api/vms/*/shutdown", "POST /api/vms/*/forceoff",
		"POST /api/vms/*/reboot", "POST /api/vms/*/suspend", "POST /api/vms/*/resume",
		"POST /api/vms/*/power/*",
	}

	backupRules = []string{
		"GET /api/vms",
		"GET /api/vms/*/backup/targets", "GET /api/vms/*/backup/jobs", "POST /api/vms/*/backup",
		"GET /api/backup/targets", "GET /api/backup/targets/*/files", "GET /api/backup/targets/*/chains",
		"GET /api/backup/targets/checkpoints/*", "GET /api/backup/targets/*/verify",
		"GET /api/backup/schedules", "GET /api/backup/jobs", "GET /api/backup/verify-results",
		"POST /api/backup/targets/*/run", "POST /api/backup/schedules/*/run",
		"POST /api/backup/targets/*/verify-restore",
	}

	readRules = append([]string{
		"GET /api/vms/snapshots", "GET /api/vms/incus-profiles", "GET /api/vms/incus-images",
		"GET /api/vms/*",
		"GET /api/vms/*/firewall", "GET /api/vms/*/disks", "GET /api/vms/*/disks/*/probe",
		"GET /api/vms/*/networks", "GET /api/vms/*/proxies", "GET /api/vms/*/vlan-support",
		"GET /api/vms/*/meta", "GET /api/vms/*/guest-info", "GET /api/vms/*/alerts",
		"GET /api/vms/*/boot", "GET /api/vms/*/autostart", "GET /api/vms/*/snapshots",
		"GET /api/vms/*/schedule", "GET /api/vms/*/logs",
		"GET /api/vms/*/backup/targets", "GET /api/vms/*/backup/jobs",
		"GET /api/host/interfaces", "GET /api/host/disks", "GET /api/host/disks/filesystems",
		"GET /api/host/disks/smart", "GET /api/host/capabilities", "GET /api/host/usb-devices",
		"GET /api/host/pci-devices", "GET /api/host/pci-preflight", "GET /api/host/zvols",
		"GET /api/host/zpools", "GET /api/host/raid", "GET /api/host/updates",
		"GET /api/storage/**", "GET /api/networks/**", "GET /api/images/**",
		"GET /api/templates", "GET /api/appliances", "GET /api/groups", "GET /api/teams", "GET /api/tags",
		"GET /api/jobs/**", "GET /api/events",
		"GET /api/nodes", "GET /api/nodes/summary",
		"GET /api/cluster/members", "GET /api/incus/healing",
		"GET /api/ha/readiness", "GET /api/ha/workloads", "GET /api/ha/workloads/*/*",
		"GET /api/backup/targets", "GET /api/backup/targets/*/files", "GET /api/backup/targets/*/chains",
		"GET /api/backup/schedules", "GET /api/backup/jobs", "GET /api/backup/verify-results",
	}, metricsRules...)

	vmRules = slices.Concat(readRules, powerRules, []string{
		"POST /api/vms", "PATCH /api/vms/*", "DELETE /api/vms/*",
		"POST /api/vms/*/migrate", "POST /api/vms/*/migrate/preflight", "POST /api/vms/*/move",
		"POST /api/vms/*/disks", "PUT /api/vms/*/disks/*", "DELETE /api/vms/*/disks/*",
		"POST /api/vms/*/disks/*/resize", "POST /api/vms/*/disks/*/bus",
		"POST /api/vms/*/networks", "PATCH /api/vms/*/networks/*", "DELETE /api/vms/*/networks/*",
		"POST /api/vms/*/proxies", "DELETE /api/vms/*/proxies/*",
		"PUT /api/vms/*/meta", "PUT /api/vms/*/firewall", "PUT /api/vms/*/schedule",
		"POST /api/vms/*/clone", "POST /api/vms/*/batch-clone", "POST /api/vms/*/move-storage",
		"POST /api/vms/*/boot", "POST /api/vms/*/autostart",
		"POST /api/vms/*/snapshots", "DELETE /api/vms/*/snapshots/*", "POST /api/vms/*/snapshots/*/revert",
		"POST /api/vms/*/backup",
		"POST /api/templates/*/instantiate",
	})

	scopeRules = map[string][]string{
		ScopeRead:    readRules,
		ScopeMetrics: metricsRules,
		ScopePower:   powerRules,
		ScopeVMs:     vmRules,
		ScopeBackup:  backupRules,
	}
)

// Rules returns the "METHOD pattern" list of a scope.
func Rules(scope string) []string { return slices.Concat(everyScope, scopeRules[scope]) }

// NormalizeScopes checks the scopes asked for a new token.
func NormalizeScopes(in []string) ([]string, error) {
	var out []string
	for _, s := range in {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" || slices.Contains(out, s) {
			continue
		}
		if s != ScopeAll && scopeRules[s] == nil {
			return nil, fmt.Errorf("unknown token scope %q (valid: %s)", s, strings.Join(Scopes(), ", "))
		}
		out = append(out, s)
	}
	if len(out) > 1 && slices.Contains(out, ScopeAll) {
		return nil, fmt.Errorf("scope %q cannot be combined with others", ScopeAll)
	}
	return out, nil
}

// Allows reports whether the token can make this request. path must be the
// one the router matches on (URL.RawPath when set).
func (t Token) Allows(method, path string) bool {
	limited := false
	for _, scope := range t.Scopes {
		switch scope {
		case ScopeAll:
			return true
		case "":
			continue
		}
		limited = true
		for _, rule := range Rules(scope) {
			if m, pattern, _ := strings.Cut(rule, " "); m == method && matchPath(pattern, path) {
				return true
			}
		}
	}
	return !limited
}

func matchPath(pattern, path string) bool {
	want := strings.Split(pattern, "/")
	got := strings.Split(strings.TrimSuffix(path, "/"), "/")
	for i, w := range want {
		if w == "**" {
			return !slices.Contains(got[min(i, len(got)):], "")
		}
		if i >= len(got) || (w == "*" && got[i] == "") || (w != "*" && w != got[i]) {
			return false
		}
	}
	return len(got) == len(want)
}

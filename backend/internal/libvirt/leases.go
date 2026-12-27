package libvirt

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	libvirt "libvirt.org/go/libvirt"

	"webkvm/internal/models"
)

// Replaced by tests.
var (
	leaseDir   = "/var/lib/misc"
	selinuxDir = "/sys/fs/selinux"
)

// newLeaseFile is where the DHCP of a bridge is told to keep its leases: a file
// for each one, or they would all share the default one of dnsmasq. SELinux does
// not let dnsmasq write in /etc, and without the file it does not start.
func newLeaseFile(br string) string {
	if _, err := os.Stat(filepath.Join(selinuxDir, "enforce")); err == nil {
		return filepath.Join(leaseDir, "dnsmasq."+br+".leases")
	}
	return filepath.Join(bootDir, br+"-dnsmasq.leases")
}

func dhcpConfPath(br string) string { return filepath.Join(bootDir, br+"-dnsmasq.conf") }
func dhcpUnitName(br string) string { return "webkvm-" + br + "-dnsmasq.service" }

// dhcpOption returns the value of an option in the DHCP configuration of a
// bridge.
func dhcpOption(conf, option string) string {
	for line := range strings.Lines(conf) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), option+"="); ok {
			return v
		}
	}
	return ""
}

// leaseFilePath is the lease file that the DHCP of a bridge uses.
func leaseFilePath(br string) string {
	if conf, err := os.ReadFile(dhcpConfPath(br)); err == nil { // lgtm[go/path-injection] - callers validate the name
		if f := dhcpOption(string(conf), "dhcp-leasefile"); f != "" {
			return f
		}
	}
	return newLeaseFile(br)
}

// moveLeasesOutOfEtc fixes the DHCP that earlier versions left unable to start
// on hosts with SELinux.
func moveLeasesOutOfEtc() {
	files, _ := filepath.Glob(filepath.Join(bootDir, "*-dnsmasq.conf"))
	for _, f := range files {
		br := strings.TrimSuffix(filepath.Base(f), "-dnsmasq.conf")
		conf, err := os.ReadFile(f) // lgtm[go/path-injection] - listed from our folder
		if err != nil || !safeBridgeName(br) {
			continue
		}
		old, now := dhcpOption(string(conf), "dhcp-leasefile"), newLeaseFile(br)
		if old == "" || filepath.Dir(old) != bootDir || old == now {
			continue
		}
		if data, err := os.ReadFile(old); err == nil {
			_ = os.WriteFile(now, data, 0o644) // lgtm[go/path-injection] - name checked above
		}
		if err := os.WriteFile(f, []byte(strings.Replace(string(conf), "dhcp-leasefile="+old, "dhcp-leasefile="+now, 1)), 0o644); err != nil {
			slog.Default().Warn("network_dhcp_not_fixed", "bridge", br, "err", err)
			continue
		}
		_ = os.Remove(old)
		// Without its bridge, whoever makes it starts it.
		if isLinuxBridge(br) {
			if err := startDHCP(br); err != nil {
				slog.Default().Warn("network_dhcp_not_fixed", "bridge", br, "err", err)
				continue
			}
		}
		slog.Default().Info("network_dhcp_fixed", "bridge", br, "leases", now)
	}
}

// onlyByMAC makes the DHCP tell its guests apart by their MAC. By default it uses
// the identifier that they send, and systemd-networkd makes it from the machine-id:
// a clone got the address of the VM that it comes from.
const onlyByMAC = "dhcp-ignore-clid\n"

// dhcpKnowsByMAC tells whether dnsmasq has the option: RHEL 8 has 2.79, too old.
func dhcpKnowsByMAC() bool {
	out, _ := bootRunner.RunWithTimeout("dnsmasq", bootTimeout, "--help")
	return strings.Contains(string(out), "--"+strings.TrimSpace(onlyByMAC))
}

// identifyGuestsByMAC puts the option in the DHCP of the networks made by earlier
// versions. The guests keep their address.
func identifyGuestsByMAC() {
	files, _ := filepath.Glob(filepath.Join(bootDir, "*-dnsmasq.conf"))
	known := false
	for _, f := range files {
		br := strings.TrimSuffix(filepath.Base(f), "-dnsmasq.conf")
		before, err := os.ReadFile(f) // lgtm[go/path-injection] - listed from our folder
		if err != nil || !safeBridgeName(br) || strings.Contains(string(before), onlyByMAC) {
			continue
		}
		if known = known || dhcpKnowsByMAC(); !known {
			return
		}
		conf := strings.TrimRight(string(before), "\n") + "\n" + onlyByMAC
		if err := os.WriteFile(f, []byte(conf), 0o644); err != nil {
			slog.Default().Warn("network_dhcp_not_fixed", "bridge", br, "err", err)
			continue
		}
		if !isLinuxBridge(br) { // whoever makes the bridge starts its DHCP
			continue
		}
		_, _ = bootRunner.RunWithTimeout("systemctl", bootTimeout, "stop", dhcpUnitName(br))
		if data, err := os.ReadFile(leaseFilePath(br)); err == nil {
			_ = os.WriteFile(leaseFilePath(br), []byte(lastLeasePerMAC(string(data))), 0o644)
		}
		if err := startDHCP(br); err != nil {
			slog.Default().Warn("network_dhcp_not_fixed", "bridge", br, "err", err)
			if os.WriteFile(f, before, 0o644) == nil {
				_ = startDHCP(br)
			}
			continue
		}
		slog.Default().Info("network_dhcp_by_mac", "bridge", br)
	}
}

// lastLeasePerMAC drops the older leases of each guest. The first boot can take one
// with another identifier, and the DHCP could then prefer its address to the one
// in use.
func lastLeasePerMAC(leases string) string {
	type lease struct {
		expiry int64
		line   string
	}
	last := map[string]lease{}
	var order []string
	for line := range strings.Lines(leases) {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		expiry, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		if expiry == 0 { // never expires
			expiry = math.MaxInt64
		}
		old, seen := last[fields[1]]
		if !seen {
			order = append(order, fields[1])
		}
		if !seen || expiry > old.expiry {
			last[fields[1]] = lease{expiry, strings.TrimSpace(line) + "\n"}
		}
	}
	var out strings.Builder
	for _, mac := range order {
		out.WriteString(last[mac].line)
	}
	return out.String()
}

// dhcpSettles is how long the DHCP of a bridge has to be up to be taken as
// started: with a bad configuration it stops at once. Replaced by tests.
var dhcpSettles = 700 * time.Millisecond

// startDHCP starts the DHCP of a bridge, or starts it again.
func startDHCP(br string) error {
	unit := dhcpUnitName(br)
	if out, err := bootRunner.RunWithTimeout("systemctl", bootTimeout, "restart", unit); err != nil {
		return fmt.Errorf("start the DHCP of %q: %w (%s)", br, err, strings.TrimSpace(string(out)))
	}
	time.Sleep(dhcpSettles)
	if _, err := bootRunner.RunWithTimeout("systemctl", bootTimeout, "is-active", "--quiet", unit); err != nil {
		why, _ := bootRunner.RunWithTimeout("journalctl", bootTimeout, "-u", unit, "-t", "dnsmasq", "-n", "3", "-o", "cat", "--no-pager")
		return fmt.Errorf("the DHCP of %q does not stay up: %s", br, strings.Join(strings.FieldsFunc(string(why), func(r rune) bool { return r == '\n' }), "; "))
	}
	return nil
}

// parseLeases parses dnsmasq leasefile content from an io.Reader: one lease per line,
// "<expiry-epoch> <mac> <ip> <hostname-or-*> <client-id-or-*>".
func parseLeases(r io.Reader) ([]models.DHCPLease, error) {
	leases := []models.DHCPLease{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue // malformed/short line — skip, don't fail the whole read
		}
		epoch, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		mac, ip, host := fields[1], fields[2], fields[3]
		if host == "*" {
			host = ""
		}
		clientID := ""
		if len(fields) >= 5 && fields[4] != "*" {
			clientID = fields[4]
		}
		leases = append(leases, models.DHCPLease{
			MAC:      mac,
			IP:       ip,
			Hostname: host,
			ClientID: clientID,
			Expiry:   time.Unix(epoch, 0),
		})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return leases, nil
}

// readLeases parses a dnsmasq leasefile: one lease per line,
// "<expiry-epoch> <mac> <ip> <hostname-or-*> <client-id-or-*>". A
// missing file (DHCP never enabled on this bridge, or no lease issued
// yet) is not an error — it returns an empty, non-nil slice.
func readLeases(br string) ([]models.DHCPLease, error) {
	f, err := os.Open(leaseFilePath(br))
	if os.IsNotExist(err) {
		return []models.DHCPLease{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseLeases(f)
}

// NetworkLeases returns the active DHCP leases for a bridge. Returns an
// empty slice, never an error, for a "direct" network, one with DHCP
// off, or one with no leasefile yet — those all look the same from
// here (no dnsmasq unit for this bridge).
func (c *Connector) NetworkLeases(name string) ([]models.DHCPLease, error) {
	if !isLinuxBridge(name) {
		// Native libvirt network name (e.g. "default", "qa-nat"): libvirt runs
		// its own dnsmasq, so ask libvirt rather than looking for our unit.
		if conn := c.Get(); conn != nil && validNetLabel(name) {
			if nw, err := conn.LookupNetworkByName(name); err == nil {
				defer nw.Free()
				return libvirtNetworkLeases(nw), nil
			}
		}
		return nil, fmt.Errorf("bridge %q not found: %w", name, ErrNetworkNotFound)
	}
	if !dnsmasqUnitExists(name) {
		// Linux bridge backing a libvirt virtual network without a WebKVM unit.
		for _, ln := range c.libvirtNetworks() {
			if ln.Bridge == name {
				if conn := c.Get(); conn != nil {
					if nw, err := conn.LookupNetworkByName(ln.Name); err == nil {
						defer nw.Free()
						return libvirtNetworkLeases(nw), nil
					}
				}
				break
			}
		}
		return []models.DHCPLease{}, nil
	}
	return readLeases(name)
}

// libvirtNetworkLeases returns the leases reported by libvirt's own dnsmasq.
// Drivers or permissions that do not expose lease listing yield an empty list
// rather than turning a valid network's page into a 404/500 error.
func libvirtNetworkLeases(nw *libvirt.Network) []models.DHCPLease {
	if active, _ := nw.IsActive(); !active {
		return []models.DHCPLease{}
	}
	raw, err := nw.GetDHCPLeases()
	if err != nil {
		return []models.DHCPLease{}
	}
	return libvirtLeasesFromList(raw)
}

func libvirtLeasesFromList(raw []libvirt.NetworkDHCPLease) []models.DHCPLease {
	out := make([]models.DHCPLease, 0, len(raw))
	for _, l := range raw {
		if l.IPaddr == "" || net.ParseIP(l.IPaddr) == nil {
			continue
		}
		hostname := l.Hostname
		if hostname == "*" {
			hostname = ""
		}
		out = append(out, models.DHCPLease{
			IP:       l.IPaddr,
			MAC:      strings.ToLower(l.Mac),
			Hostname: hostname,
			ClientID: l.Clientid,
			Expiry:   l.ExpiryTime,
		})
	}
	return out
}

// ErrLeaseNotFound is returned by ReleaseNetworkLease when the given
// (ip, mac) pair isn't in the bridge's current lease table. dhcp_release
// itself can't tell us this — it just fires a DHCPRELEASE packet and
// exits 0 whether or not that address was ever leased — so this package
// checks the leasefile first rather than reporting a silent no-op as a
// success.
var ErrLeaseNotFound = errors.New("lease not found")

// ReleaseNetworkLease asks dnsmasq to release one active lease via the
// dhcp_release companion binary (a real DHCPRELEASE) so the address is
// immediately free for reassignment. dnsmasq's in-memory lease table is
// authoritative — editing the leasefile directly and signaling dnsmasq
// is not a correctness-equivalent fallback (a periodic leasefile flush
// can overwrite the edit), so this deliberately does not attempt one:
// it returns a clear, actionable error when dhcp_release isn't
// installed instead.
func (c *Connector) ReleaseNetworkLease(br, ip, mac string) error {
	if !isLinuxBridge(br) {
		return fmt.Errorf("bridge %q not found: %w", br, ErrNetworkNotFound)
	}
	if net.ParseIP(ip) == nil {
		return fmt.Errorf("invalid IP %q", ip)
	}
	if _, err := net.ParseMAC(mac); err != nil {
		return fmt.Errorf("invalid MAC %q", mac)
	}
	leases, err := readLeases(br)
	if err != nil {
		return fmt.Errorf("reading leases for %q: %w", br, err)
	}
	var leaseClientID string
	found := false
	for _, l := range leases {
		if l.IP == ip && strings.EqualFold(l.MAC, mac) {
			found = true
			leaseClientID = l.ClientID
			break
		}
	}
	if !found {
		return fmt.Errorf("no active lease %s (%s) on %q: %w", ip, mac, br, ErrLeaseNotFound)
	}
	path, err := exec.LookPath("dhcp_release")
	if err != nil {
		return fmt.Errorf("dhcp_release not installed — cannot release lease %s (%s) on %q; install your distro's dnsmasq companion tools package (e.g. dnsmasq-utils)", ip, mac, br)
	}
	args := []string{br, ip, mac}
	if leaseClientID != "" {
		args = append(args, leaseClientID)
	}
	out, err := exec.Command(path, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("dhcp_release %s %s %s: %v (%s)", br, ip, mac, err, strings.TrimSpace(string(out)))
	}
	return nil
}

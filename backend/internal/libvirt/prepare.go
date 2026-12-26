package libvirt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"libvirt.org/go/libvirt"

	"webkvm/internal/safego"
)

// startPoolWait is how long libvirt may take to start a pool whose server has
// answered.
const startPoolWait = time.Minute

// Prepare connects with libvirt as soon as it is there and sets up in it what
// WebKVM needs. It tries until ctx ends. The pools that start with the host are
// waited for up to wait. offline is called while libvirt is still not there
// after that time.
func (c *Connector) Prepare(ctx context.Context, wait time.Duration, offline func()) {
	started := time.Now()
	for pause := time.Second; ; pause = min(2*pause, 15*time.Second) {
		err := c.Open()
		if err == nil {
			break
		}
		slog.Warn("libvirt_connect_failed", "uri", c.uri, "err", err, "retry_in", pause.String())
		if time.Since(started) >= wait {
			offline()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
	slog.Info("libvirt_connected", "uri", c.uri)
	_ = c.WaitForPools(ctx, wait)
	c.EnsureDefaults()

	// A crash in the middle of an import leaves its files behind. Those of
	// one that goes on are never this old.
	stats, err := c.CleanupStaleImports(time.Hour)
	if err != nil {
		slog.Warn("stale_import_cleanup_failed", "err", err)
	} else if stats.TmpFiles > 0 || stats.OvaDirs > 0 {
		slog.Info("janitor_cleanup_done", "tmp_files", stats.TmpFiles, "ova_dirs", stats.OvaDirs,
			"bytes_freed", stats.BytesFree)
	}

	// The passwords are in libvirt; here is only which one belongs to which
	// pool. If libvirt was installed again they have to be entered again.
	for _, s := range []struct {
		name string
		load func(*Connector) error
		test func(context.Context, *Connector) error
	}{
		{"cifs", LoadCIFSSecrets, VerifyCIFSSecretsConsistency},
		{"chap", LoadCHAPSecrets, VerifyCHAPSecretsConsistency},
	} {
		if err := s.load(c); err != nil {
			slog.Warn("pool_secrets_load_failed", "type", s.name, "err", err)
		}
		if err := s.test(ctx, c); err != nil {
			slog.Warn("pool_secrets_inconsistent", "type", s.name, "err", err)
		}
	}
}

// WaitForPools waits up to timeout for the pools that start with the host, and
// starts those that libvirt could not, with the VMs that needed them.
func (c *Connector) WaitForPools(ctx context.Context, timeout time.Duration) error {
	return c.waitForPools(ctx, timeout, hostUptime())
}

func (c *Connector) waitForPools(ctx context.Context, timeout, uptime time.Duration) error {
	if timeout <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	slog.Info("libvirt_wait_pools_start", "timeout_sec", timeout.Seconds())
	var started []poolRef
	defer func() {
		for _, ref := range started {
			c.startMissed(ref, uptime > 0 && uptime <= lateWindow)
		}
	}()
	for {
		var pending []string
		refs, err := c.poolRefs()
		if err != nil {
			pending = append(pending, err.Error())
		}
		for _, ref := range refs {
			if ref.active || !ref.autostart {
				continue
			}
			if err := c.startPool(ctx, ref); err != nil {
				slog.Debug("libvirt_pool_start_pending", "pool", ref.name, "err", err)
				pending = append(pending, ref.name)
			} else {
				started = append(started, ref)
			}
		}
		if len(pending) == 0 {
			slog.Info("libvirt_wait_pools_complete")
			return nil
		}
		select {
		case <-ctx.Done():
			slog.Warn("libvirt_wait_pools_timeout", "pending", strings.Join(pending, ", "))
			return nil
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// startPool starts a pool once its server answers: to mount a share whose server
// is off takes minutes, with a call to libvirt occupied.
func (c *Connector) startPool(ctx context.Context, ref poolRef) error {
	if err := poolServerAnswers(ctx, ref); err != nil {
		return err
	}
	_, err := c.starting.Ask(ref.name, startPoolWait, func() (struct{}, error) {
		defer c.poolsChanged()
		conn := c.storage()
		if conn == nil {
			return struct{}{}, errNoConnection
		}
		pool, err := conn.LookupStoragePoolByName(ref.name)
		if err != nil {
			return struct{}{}, err
		}
		defer pool.Free()
		if ref.active {
			// For libvirt it is, but its share is no longer mounted.
			if err := pool.Destroy(); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, pool.Create(0)
	})
	if err == nil {
		slog.Info("libvirt_pool_started", "pool", ref.name)
	}
	return err
}

// poolServerAnswers returns an error if the server of a pool cannot be reached.
func poolServerAnswers(ctx context.Context, ref poolRef) error {
	host := extractSourceHost(ref.xml)
	if host == "" {
		return nil
	}
	port := ""
	if p := extractSourcePort(ref.xml); p > 0 {
		port = strconv.Itoa(p)
	}
	switch extractPoolType(ref.xml) {
	case "netfs":
		return serverAnswers(ctx, extractPoolFormatFromXML(ref.xml), host, port)
	case "iscsi":
		return serverAnswers(ctx, "iscsi", host, port)
	}
	return nil
}

// shareServerAnswers is poolServerAnswers also for the shares that WebKVM mounts
// itself.
func shareServerAnswers(ctx context.Context, ref poolRef) error {
	if extractPoolType(ref.xml) != "dir" {
		return poolServerAnswers(ctx, ref)
	}
	_, host, err := smbMount(ref)
	if err != nil {
		return err
	}
	return serverAnswers(ctx, "cifs", host, "")
}

// smbMount returns the unit that mounts the share of a pool and its server.
func smbMount(ref poolRef) (name, host string, err error) {
	name, ok := ownSMBUnit(ref.path)
	if !ok {
		return "", "", fmt.Errorf("pool %s has no mount unit", ref.name)
	}
	unit, err := os.ReadFile(filepath.Join(unitDir, name)) // lgtm[go/path-injection] - systemd-escape's own output
	if err != nil {
		return "", "", err
	}
	if host = smbUnitHost(string(unit)); host == "" {
		return "", "", fmt.Errorf("unit %s does not say which server to mount", name)
	}
	return name, host, nil
}

// mountShare mounts the share of a pool that WebKVM mounts itself.
func mountShare(ctx context.Context, ref poolRef) error {
	name, host, err := smbMount(ref)
	if err != nil {
		return err
	}
	if err := serverAnswers(ctx, "cifs", host, ""); err != nil {
		return err
	}
	if out, err := systemctl("start", name); err != nil {
		return fmt.Errorf("mount %s: %w (%s)", ref.path, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// smbUnitHost returns the server of a unit that mounts //server/share.
func smbUnitHost(unit string) string {
	for line := range strings.Lines(unit) {
		if share, ok := strings.CutPrefix(strings.TrimSpace(line), "What=//"); ok {
			host, _, _ := strings.Cut(share, "/")
			return strings.Trim(host, "[]")
		}
	}
	return ""
}

// KeepPools starts the pools on other machines again when these come back.
// libvirt only tries once, when the host starts, and then a server that takes
// longer than the host is left out. tell is called when a pool stops working,
// with the reason, and when it works again.
func (c *Connector) KeepPools(ctx context.Context, every time.Duration, tell func(pool string, down error)) {
	func() {
		defer safego.Recover("share_pool_options")
		c.updateSharePools()
	}()
	uptime := hostUptime()
	k := poolKeeper{c: c, tell: tell, atBoot: uptime > 0 && uptime <= lateWindow}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		func() {
			defer safego.Recover("keep_pools")
			k.check(ctx)
			k.startLate()
		}()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// updateSharePools gives the pools of earlier versions the mount options of new
// ones. They apply from the next time each pool starts.
func (c *Connector) updateSharePools() {
	refs, err := c.poolRefs()
	if err != nil {
		return
	}
	for _, ref := range refs {
		if withMountOptions(ref.xml) == ref.xml {
			continue
		}
		if err := c.updateSharePool(ref.name); err != nil {
			slog.Warn("share_pool_update_failed", "pool", ref.name, "err", err)
		}
	}
}

func (c *Connector) updateSharePool(name string) error {
	conn := c.storage()
	if conn == nil {
		return errNoConnection
	}
	// Its server may be off: only libvirt's configuration is read here.
	pool, err := conn.LookupStoragePoolByName(name)
	if err != nil {
		return err
	}
	defer pool.Free()
	old, err := pool.GetXMLDesc(libvirt.STORAGE_XML_INACTIVE)
	if err != nil {
		return err
	}
	updated := withMountOptions(old)
	if updated == old {
		return nil
	}
	redefined, err := conn.StoragePoolDefineXML(updated, 0)
	if err != nil {
		return err
	}
	_ = redefined.Free()
	slog.Info("share_pool_updated", "pool", name)
	return nil
}

type poolKeeper struct {
	atBoot bool
	c      *Connector
	tell   func(pool string, down error)
	down   map[string]*poolOutage // nil until the first check
	late   map[string]bool        // the VMs startLate has tried
}

type poolOutage struct {
	checks int
	// always means that the pool has not worked since WebKVM started: the VMs
	// that start with the host could not if they have something in it.
	always bool
}

// tellAfter is how many checks in a row a pool has to fail before telling: a
// server that only restarts a service is back before.
const tellAfter = 2

func (k *poolKeeper) check(ctx context.Context) {
	refs, err := k.c.poolRefs()
	if err != nil {
		return
	}
	first := k.down == nil
	if first {
		k.down = make(map[string]*poolOutage)
	}
	seen := make(map[string]bool)
	for _, ref := range refs {
		if _, deleting := k.c.deleting.Load(ref.name); deleting || !ref.isElsewhere() {
			continue
		}
		outage := k.down[ref.name]
		if ref.active {
			k.c.stoppedPools.Delete(ref.name)
		} else if _, failed := k.c.stoppedPools.Load(ref.name); !ref.autostart || outage == nil && !first && !failed {
			continue // somebody stopped it
		}
		seen[ref.name] = true
		err := k.revive(ctx, ref)
		switch {
		case err != nil && outage == nil:
			outage = &poolOutage{always: first}
			k.down[ref.name] = outage
			slog.Warn("pool_down", "pool", ref.name, "err", err)
			fallthrough
		case err != nil:
			if outage.checks++; outage.checks == tellAfter && k.tell != nil {
				k.tell(ref.name, err)
			}
		case outage != nil:
			slog.Info("pool_back", "pool", ref.name)
			if outage.checks >= tellAfter && k.tell != nil {
				k.tell(ref.name, nil)
			}
			delete(k.down, ref.name)
			if outage.always {
				k.c.startMissed(ref, k.atBoot)
			}
		}
	}
	for name := range k.down {
		if !seen[name] {
			delete(k.down, name)
		}
	}
}

// revive returns nil if a pool can be used, after starting or mounting it if it
// had to.
func (k *poolKeeper) revive(ctx context.Context, ref poolRef) error {
	if !ref.active {
		return k.c.startPool(ctx, ref)
	}
	_, err := k.c.folder(ref)
	if err == nil || !ref.isShare() || hostMounts.Mounted(filepath.Clean(ref.path)) {
		return err
	}
	if extractPoolType(ref.xml) == "netfs" {
		return k.c.startPool(ctx, ref)
	}
	if err := mountShare(ctx, ref); err != nil {
		return err
	}
	return k.c.RefreshPool(ref.name)
}

// isElsewhere reports whether a pool needs another machine.
func (ref poolRef) isElsewhere() bool {
	switch extractPoolType(ref.xml) {
	case "iscsi", "iscsi-direct", "rbd", "gluster", "sheepdog":
		return true
	}
	return ref.isShare()
}

// lateWindow is how long after the host started a VM is still started late.
const lateWindow = 10 * time.Minute

// startLate starts, once, the VMs that libvirt could not start with the host
// because a bridge was not there yet: Incus and Docker make theirs after it.
func (k *poolKeeper) startLate() {
	conn := k.c.Get()
	if conn == nil || k.c.isRemote() || hostUptime() > lateWindow {
		return
	}
	doms, err := conn.ListAllDomains(libvirt.CONNECT_LIST_DOMAINS_INACTIVE | libvirt.CONNECT_LIST_DOMAINS_AUTOSTART)
	if err != nil {
		return
	}
	for i := range doms {
		name, _ := doms[i].GetName()
		id, _ := doms[i].GetUUIDString()
		_, reason, serr := doms[i].GetState()
		desc, derr := doms[i].GetXMLDesc(0)
		_ = doms[i].Free()
		if serr != nil || derr != nil || k.late[id] || libvirt.DomainShutoffReason(reason) != libvirt.DOMAIN_SHUTOFF_FAILED {
			continue
		}
		bridges := bridgesOf(desc)
		if len(bridges) == 0 || slices.ContainsFunc(bridges, func(br string) bool { return !isLinuxBridge(br) }) {
			continue
		}
		if k.late == nil {
			k.late = make(map[string]bool)
		}
		k.late[id] = true
		if err := k.c.StartDomain(id); err != nil && !errors.Is(err, ErrDomainAlreadyRunning) {
			slog.Warn("vm_late_autostart_failed", "vm", name, "err", err)
			continue
		}
		slog.Info("vm_late_autostart", "vm", name, "bridges", bridges)
	}
}

func hostUptime() time.Duration {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return 0
	}
	return time.Duration(info.Uptime) * time.Second
}

var bridgeSourceRE = regexp.MustCompile(`<source\b[^>]*\bbridge=['"]([^'"]+)['"]`)

// bridgesOf returns the bridges the cards of a VM are plugged into.
func bridgesOf(desc string) []string {
	var out []string
	for _, m := range bridgeSourceRE.FindAllStringSubmatch(desc, -1) {
		out = append(out, m[1])
	}
	return out
}

// startMissed starts the VMs that should have started with the host but could
// not because a pool was not there yet.
func (c *Connector) startMissed(ref poolRef, atBoot bool) {
	conn := c.Get()
	if conn == nil || ref.path == "" {
		return
	}
	doms, err := conn.ListAllDomains(libvirt.CONNECT_LIST_DOMAINS_INACTIVE | libvirt.CONNECT_LIST_DOMAINS_AUTOSTART)
	if err != nil {
		slog.Warn("pool_back_list_vms_failed", "pool", ref.name, "err", err)
		return
	}
	for i := range doms {
		name, _ := doms[i].GetName()
		id, missed := c.missedStart(&doms[i], ref, atBoot)
		_ = doms[i].Free()
		if !missed {
			continue
		}
		if err := c.StartDomain(id); err != nil && !errors.Is(err, ErrDomainAlreadyRunning) {
			slog.Warn("vm_autostart_after_pool_failed", "vm", name, "pool", ref.name, "err", err)
			continue
		}
		slog.Info("vm_autostart_after_pool", "vm", name, "pool", ref.name)
	}
}

// missedStart reports whether a VM has not run since the host started, or tried
// and failed, and has something in a pool.
func (c *Connector) missedStart(dom *libvirt.Domain, ref poolRef, atBoot bool) (id string, missed bool) {
	state, reason, err := dom.GetState()
	if err != nil || state != libvirt.DOMAIN_SHUTOFF {
		return "", false
	}
	switch libvirt.DomainShutoffReason(reason) {
	case libvirt.DOMAIN_SHUTOFF_UNKNOWN:
		// Restarting libvirt can also erase the reason for a manual stop.
		if !atBoot {
			return "", false
		}
	case libvirt.DOMAIN_SHUTOFF_FAILED:
	default:
		return "", false // somebody stopped it
	}
	desc, err := dom.GetXMLDesc(0)
	if err != nil {
		return "", false
	}
	files, _, err := c.domainFiles(desc, true)
	if err != nil {
		return "", false
	}
	id, err = dom.GetUUIDString()
	for _, file := range files {
		if within(ref.path, file) {
			return id, err == nil
		}
	}
	return "", false
}

func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

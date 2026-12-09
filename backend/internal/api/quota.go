package api

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/models"
)

// quotaUsage is the current resource consumption of one owner.
type quotaUsage struct {
	VMs   int64
	VCPUs int64
	RAMMB int64
	Disk  int64 // GB (global total, summed across pools)
}

// ownerOf returns the owner_id recorded in a VM's metadata ("" = none).
func (h *Handler) ownerOf(vmID string) string {
	if h.compute == nil {
		return ""
	}
	meta, err := h.compute.GetVMMeta(vmID)
	if err != nil {
		return ""
	}
	return meta.OwnerID
}

// vmTotalDiskGB returns the VM's total disk usage in GB, summing every
// disk that counts against quota. When no quota-counted disk is present
// and no excluded block/ZVol disk was reported, it falls back to vm.DiskGB.
func vmTotalDiskGB(vm models.VM) int64 {
	var total int64
	for _, gb := range vmTotalDiskByPool(vm) {
		total += gb
	}
	return total
}

func isExcludedBlockDisk(d models.DiskInfo) bool {
	return d.Type == "block" || d.BlockDev != "" || d.ZVol != ""
}

// countsAgainstQuota reports whether a disk entry consumes the owner's
// storage allowance. vm.Disks is the unfiltered libvirt view, so it also
// contains CD-ROM devices: an attached install ISO was billed to the
// user like a real disk, and — since every ISO now lives in a named ISO
// pool rather than an unnamed path — it also ate the per-pool quota of a
// pool the user can never write to. Mounting a 6 GB Windows ISO must not
// cost 6 GB of anyone's quota; the image is shared, read-only, and not
// the user's to begin with. Block disks and ZFS zvols are also excluded as
// they are admin-managed raw block devices outside pool storage quotas.
func countsAgainstQuota(d models.DiskInfo) bool {
	return d.Device != "cdrom" && !d.ReadOnly && !isExcludedBlockDisk(d)
}

// vmTotalDiskByPool groups a VM's disk usage by storage pool.
// When no quota-counted disk is present, it falls back to vm.DiskGB under
// the unattributed key "" only if no excluded block/ZVol disk was reported,
// so block/ZVol disks cannot be billed via vm.DiskGB.
func vmTotalDiskByPool(vm models.VM) map[string]int64 {
	m := map[string]int64{}
	var seen bool
	var hasBlock bool
	for _, d := range vm.Disks {
		if isExcludedBlockDisk(d) {
			hasBlock = true
		}
		if !countsAgainstQuota(d) {
			continue
		}
		m[d.Pool] += d.SizeGB
		seen = true
	}
	if seen || hasBlock {
		return m
	}
	if vm.DiskGB > 0 {
		m[""] = vm.DiskGB // fallback when disk details are unavailable
	}
	return m
}

// usageOf sums the resources of every VM owned by username.
// Admin-created VMs with no owner are not counted for any user.
// The disk figure is the accurate per-disk total (see vmTotalDiskGB).
func (h *Handler) usageOf(username string) (quotaUsage, error) {
	var u quotaUsage
	if h.compute == nil {
		return u, nil
	}
	vms, err := h.compute.ListDomains()
	if err != nil {
		return u, err
	}
	for _, vm := range vms {
		if vm.OwnerID != username {
			continue
		}
		u.VMs++
		u.VCPUs += int64(vm.VCPUs)
		u.RAMMB += vm.RAMMB
		u.Disk += vmTotalDiskGB(vm)
	}
	return u, nil
}

// unassignedUsage sums the resources of VMs that have no recorded owner.
// They consume the host but belong to nobody's quota, so an administrator
// needs to see them instead of meeting them later as unexplained capacity.
func (h *Handler) unassignedUsage() (quotaUsage, error) {
	var u quotaUsage
	if h.compute == nil {
		return u, nil
	}
	vms, err := h.compute.ListDomains()
	if err != nil {
		return u, err
	}
	for _, vm := range vms {
		if vm.OwnerID != "" {
			continue
		}
		u.VMs++
		u.VCPUs += int64(vm.VCPUs)
		u.RAMMB += vm.RAMMB
		u.Disk += vmTotalDiskGB(vm)
	}
	return u, nil
}

// diskUsageByPool sums each owned VM's disk usage grouped by pool. The
// disk quota is global across all of a user's VMs (regardless of power
// state) and may additionally be capped per pool via Quota.PoolQuotas.
func (h *Handler) diskUsageByPool(username string, includeStandalone bool) (map[string]int64, error) {
	out := map[string]int64{}
	var vms []models.VM
	if h.compute != nil {
		var err error
		vms, err = h.compute.ListDomains()
		if err != nil {
			return nil, err
		}
	}
	for _, vm := range vms {
		if vm.OwnerID != username {
			continue
		}
		for pool, gb := range vmTotalDiskByPool(vm) {
			out[pool] += gb
		}
	}
	if includeStandalone {
		if err := h.addStandaloneUsage(username, vms, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// effectiveQuota returns the quota that applies to a user. Admins are
// exempt (unlimited). Non-admin users use their own quota.
func (h *Handler) effectiveQuota(username string) (models.Quota, error) {
	if h.userStore == nil {
		return models.Quota{}, nil
	}
	u, err := h.userStore.Get(username)
	if err != nil {
		return models.Quota{}, fmt.Errorf("user %q not found", username)
	}
	if u.Role == models.RoleAdmin {
		return models.Quota{}, nil // admins unlimited
	}
	return u.Quota, nil
}

// defaultPool returns the connector's default disk pool name.
func (h *Handler) defaultPool() string {
	if h.compute == nil {
		return ""
	}
	return h.compute.DiskPoolName()
}

// containerPoolName maps a requested pool onto one that can actually
// hold an Incus container, returning "" when none can be determined
// (which lets Incus fall back to its profile).
//
// The two backends have disjoint pool namespaces, and a caller asking
// to import a container generally supplies whatever pool the UI had
// selected — often a libvirt disk pool. Feeding that name to Incus
// names a pool that does not exist there, so anything that carried it
// through produced an archive pointing at a phantom pool.
func (h *Handler) containerPoolName(requested string) string {
	requested = strings.TrimSpace(requested)
	if h.compute == nil {
		return ""
	}
	pools, err := h.compute.ListStoragePools()
	if err != nil {
		return ""
	}
	// Honour the request only when it names a real container pool.
	for _, p := range pools {
		if p.Name == requested && compute.HasPurpose(p.Purpose, "container") {
			return p.Name
		}
	}
	// Otherwise prefer WebKVM's own Incus pool, then any container pool,
	// so the import lands somewhere real instead of on a made-up name.
	var fallback string
	for _, p := range pools {
		if !compute.HasPurpose(p.Purpose, "container") {
			continue
		}
		if p.Name == config.IncusPoolName {
			return p.Name
		}
		if fallback == "" {
			fallback = p.Name
		}
	}
	return fallback
}

// enforceDiskQuota is the pure disk-quota check: given the owner's
// current per-pool usage (cur) and the per-pool delta being added (add),
// it verifies both the global MaxDiskGB cap and each per-pool
// PoolQuotas limit. A negative delta (e.g. a shrink) is always allowed.
// It is separated from checkDiskQuota so the logic can be unit-tested
// without a live libvirt connection.
func enforceDiskQuota(username string, q models.Quota, cur, add map[string]int64) error {
	// Global disk cap across all pools.
	if q.MaxDiskGB > 0 {
		var curTotal, addTotal int64
		for _, v := range cur {
			curTotal += v
		}
		for _, v := range add {
			addTotal += v
		}
		if curTotal+addTotal > int64(q.MaxDiskGB) {
			return fmt.Errorf("quota exceeded: %s uses %d/%d GB disk (global)", username, curTotal+addTotal, q.MaxDiskGB)
		}
	}
	// Per-pool disk caps. Unattributed usage (key "") cannot be tied to a
	// real pool, so it still counts toward MaxDiskGB and is also charged
	// conservatively against every capped pool so it cannot grant free
	// pool headroom.
	unattributed := cur[""] + add[""]
	if unattributed < 0 {
		unattributed = 0
	}
	for pool, limit := range q.PoolQuotas {
		if limit <= 0 {
			continue
		}
		if cur[pool]+add[pool]+unattributed > int64(limit) {
			return fmt.Errorf("quota exceeded: %s uses %d/%d GB disk on pool %q", username, cur[pool]+add[pool]+unattributed, limit, pool)
		}
	}
	return nil
}

// checkDiskQuota verifies that adding addByPool (pool -> GB delta) keeps
// the owner within both the global MaxDiskGB cap (if set) and each
// per-pool PoolQuotas limit (if set). A nil addByPool performs a pure
// "current usage" check, used when powering on a VM whose disk footprint
// does not change.
func (h *Handler) checkDiskQuota(username string, addByPool map[string]int64) error {
	var reserved map[string]int64
	if addByPool != nil && h.reservations != nil {
		reserved = h.reservations.Usage(username)
	}
	return h.checkDiskQuotaExtra(username, addByPool, reserved)
}

// checkDiskQuotaExtra is checkDiskQuota with an explicit reservation map.
// The ledger runs its own check inside its critical section by calling this
// with the reservations it already holds, so they are counted exactly once.
func (h *Handler) checkDiskQuotaExtra(username string, addByPool, reserved map[string]int64) error {
	if h.userStore == nil || username == "" {
		return nil
	}
	u, err := h.userStore.Get(username)
	if err != nil {
		// Fail closed: we can't tell whether this user is quota-exempt
		// (admin) or restricted, so a transient/corrupted lookup must
		// not silently grant unlimited disk usage.
		return fmt.Errorf("cannot verify quota for %q: %w", username, err)
	}
	if u.Role == models.RoleAdmin {
		return nil
	}
	q := u.Quota
	if !q.Enabled() {
		return nil
	}
	cur, err := h.diskUsageByPool(username, addByPool != nil && hasDiskQuota(q))
	if err != nil {
		return err
	}
	for pool, gb := range reserved {
		cur[pool] += gb
	}
	return enforceDiskQuota(username, q, cur, addByPool)
}

// reserveDiskQuota reserves byPool for username and returns a release
// function that is always safe to call. The check runs inside the ledger's
// critical section, so two concurrent creations cannot both pass against the
// same usage and overrun the quota (the check-then-create TOCTOU).
func (h *Handler) reserveDiskQuota(username string, byPool map[string]int64) (func(), error) {
	return h.reserveDiskQuotaDelta(username, byPool, byPool)
}

// reserveDiskQuotaDelta holds the reservation for concurrent requests while
// checking only the additional usage for the request creating the VM.
func (h *Handler) reserveDiskQuotaDelta(username string, byPool, delta map[string]int64) (func(), error) {
	if h.reservations == nil || len(byPool) == 0 {
		// No ledger: still enforce the quota. A backend built without
		// reservations must fail closed, not skip the check.
		if err := h.checkDiskQuota(username, delta); err != nil {
			return func() {}, err
		}
		return func() {}, nil
	}
	// The TTL only bounds a leaked reservation: the ledger lives in memory,
	// so a restart clears it anyway. It is longer than any real creation
	// (clone or upload included), which must not lose its reservation and
	// reopen the race this method closes.
	id, err := h.reservations.Reserve(username, byPool, func(existing map[string]int64) error {
		return h.checkDiskQuotaExtra(username, delta, existing)
	}, 30*time.Minute)
	if err != nil {
		return func() {}, err
	}
	return func() { h.reservations.Release(id) }, nil
}

// hasDiskQuota reports whether disk usage can influence a quota decision.
func hasDiskQuota(q models.Quota) bool {
	if q.MaxDiskGB > 0 {
		return true
	}
	for _, limit := range q.PoolQuotas {
		if limit > 0 {
			return true
		}
	}
	return false
}

// addStandaloneUsage charges owned volumes that no VM references. Use the
// same domain snapshot as the attached usage sum so a disk moving between
// the two categories cannot disappear between separate domain listings.
func (h *Handler) addStandaloneUsage(username string, vms []models.VM, out map[string]int64) error {
	if h.volumeOwners == nil {
		return nil
	}
	attached := make(map[string]bool)
	for _, vm := range vms {
		for _, d := range vm.Disks {
			if d.Pool != "" && d.Source != "" {
				attached[d.Pool+"/"+filepath.Base(d.Source)] = true
			}
		}
	}
	for key, o := range h.volumeOwners.List() {
		if o.Owner != username || attached[key] {
			continue
		}
		pool, name, ok := strings.Cut(key, "/")
		if !ok || pool == "" || name == "" {
			return fmt.Errorf("cannot verify disk quota: invalid owned volume key %q", key)
		}
		capacity := o.Capacity
		if capacity <= 0 {
			// Legacy records may still lack capacity if startup could
			// not list the volume. Never treat that as free space.
			if h.compute == nil {
				return fmt.Errorf("cannot verify disk quota: storage backend unavailable for %q", key)
			}
			v, err := h.compute.GetStorageVolume(pool, name)
			if err != nil {
				return fmt.Errorf("cannot verify disk quota: cannot read capacity of %q: %w", key, err)
			}
			capacity = v.Capacity
			if capacity <= 0 {
				return fmt.Errorf("cannot verify disk quota: capacity of %q is unknown", key)
			}
		}
		out[pool] += bytesToGB(capacity)
	}
	return nil
}

// realVolumeDiskGB returns the on-disk size of a volume in rounded-up GB.
// Allocation is preferred; capacity is the fallback when the backend
// reports no allocation.
func realVolumeDiskGB(sv models.StorageVolume) int64 {
	bytes := sv.Allocated
	if bytes <= 0 {
		bytes = sv.Capacity
	}
	return bytesToGB(bytes)
}

// recheckDiskQuota is the anti-TOCTOU quota re-check (V13-DATA-01): the
// pre-flight handlers check quota against an *estimated* size minutes
// before the disk is materialized; this re-checks against the REAL
// on-disk footprint of an already-created volume. It returns an explicit
// error when the owner would now exceed their quota.
//
// Thread-safety: diskUsageByPool / GetStorageVolume read live libvirt
// snapshots and touch no shared mutable state, so concurrent re-checks
// are race-free; callers are responsible for any destructive rollback
// (removePoolImage / delete domain+disks) after a positive result.
func (h *Handler) recheckDiskQuota(owner, pool, volName string) error {
	if h.userStore == nil || owner == "" {
		return nil
	}
	u, err := h.userStore.Get(owner)
	if err != nil {
		return fmt.Errorf("cannot verify quota for %q: %w", owner, err)
	}
	if u.Role == models.RoleAdmin {
		return nil
	}
	q := u.Quota
	if !hasDiskQuota(q) {
		return nil
	}
	if h.compute == nil {
		return fmt.Errorf("cannot read real disk size of %q: storage backend unavailable", volName)
	}
	vol, err := h.compute.GetStorageVolume(pool, volName)
	if err != nil {
		return fmt.Errorf("cannot read real disk size of %q: %w", volName, err)
	}
	cur, err := h.diskUsageByPool(owner, true)
	if err != nil {
		return err
	}
	return enforceDiskQuota(owner, q, cur, map[string]int64{pool: realVolumeDiskGB(vol)})
}

// runningUsageOf sums the vCPU/RAM of the owner's *active* VMs
// (running/paused/crashed), excluding excludeID. Disk is intentionally not
// counted here — the disk quota is global across all owned VMs regardless
// of their power state (see checkDiskQuota).
func (h *Handler) runningUsageOf(username, excludeID string) (quotaUsage, error) {
	var u quotaUsage
	if h.compute == nil {
		return u, nil
	}
	vms, err := h.compute.ListDomains()
	if err != nil {
		return u, err
	}
	for _, vm := range vms {
		if vm.ID == excludeID {
			continue
		}
		if vm.OwnerID != username {
			continue
		}
		switch vm.State {
		case models.VMStateRunning, models.VMStatePaused, models.VMStateCrashed:
			u.VCPUs += int64(vm.VCPUs)
			u.RAMMB += vm.RAMMB
		}
	}
	return u, nil
}

// enforceStartQuota is the pure running-footprint check used when
// powering on / resuming a VM: it verifies the owner's running vCPU/RAM
// (curRunVCPUs/curRunRAMMB) plus the VM being started stay within quota.
// Separated from checkStartQuota so it can be unit-tested directly.
func enforceStartQuota(username string, q models.Quota, curRunVCPUs, curRunRAMMB int64, vmVCPUs int, vmRAMMB int64) error {
	if q.MaxVCPUs > 0 && curRunVCPUs+int64(vmVCPUs) > int64(q.MaxVCPUs) {
		return fmt.Errorf("quota exceeded on start: %s would use %d/%d vCPUs (running)", username, curRunVCPUs+int64(vmVCPUs), q.MaxVCPUs)
	}
	if q.MaxRAMMB > 0 && curRunRAMMB+int64(vmRAMMB) > int64(q.MaxRAMMB) {
		return fmt.Errorf("quota exceeded on start: %s would use %d/%d MB RAM (running)", username, curRunRAMMB+int64(vmRAMMB), q.MaxRAMMB)
	}
	return nil
}

// checkStartQuota blocks powering on / resuming a VM when doing so would
// push the owner's running vCPU/RAM or global/per-pool disk beyond quota.
// Admins and quota-disabled users are exempt. Disk is checked globally
// (all owned VMs, on or off) since powering on does not change disk usage.
func (h *Handler) checkStartQuota(id string) error {
	if h.compute == nil {
		return nil
	}
	vm, err := h.compute.GetDomain(id)
	if err != nil {
		// Can't size the VM; let libvirt report the start error instead.
		return nil
	}
	// Templates are inert by design: they exist to be cloned, never to
	// run directly (a running "source of truth" could drift or be left
	// mid-boot when someone instantiates from it). Block here, ahead of
	// quota/ownership checks, so this applies uniformly regardless of
	// who owns the template or whether they're quota-exempt.
	if vm.Template {
		return fmt.Errorf("cannot start %q: it is marked as a template — unset the template flag or clone it first", id)
	}
	owner := vm.OwnerID
	if owner == "" {
		return nil
	}
	if h.userStore == nil {
		return nil
	}
	u, err := h.userStore.Get(owner)
	if err != nil {
		// Fail closed (see checkDiskQuota for rationale).
		return fmt.Errorf("cannot verify quota for %q: %w", owner, err)
	}
	if u.Role == models.RoleAdmin {
		return nil
	}
	q := u.Quota
	if !q.Enabled() {
		return nil
	}
	curRun, err := h.runningUsageOf(owner, id)
	if err != nil {
		return err
	}
	if err := enforceStartQuota(owner, q, curRun.VCPUs, curRun.RAMMB, vm.VCPUs, vm.RAMMB); err != nil {
		return err
	}
	// Disk is global across all owned VMs (on or off), no delta on start.
	return h.checkDiskQuota(owner, nil)
}

// bytesToGB converts a byte count into a rounded-up GB count used for
// quota accounting. Note the explicit parens: `n/(1<<30)` — Go's shift
// operators share the multiplication precedence, so `n/1<<30` would be
// `(n/1)<<30` = n*1GB, a completely wrong magnitude.
func bytesToGB(n int64) int64 {
	if n <= 0 {
		return 0
	}
	return (n + (1 << 30) - 1) / (1 << 30)
}

// checkQuota verifies that adding the given resources for username will
// not exceed the user's quota. A zero quota dimension means unlimited.
// It returns a descriptive error when a limit would be exceeded. The disk
// dimension checked here is the global cap (MaxDiskGB); per-pool caps are
// enforced separately at the endpoints that know the target pool via
// checkDiskQuota.
func (h *Handler) checkQuota(username string, addVMs, addVCPUs, addRAMMB, addDiskGB int64) error {
	if h.userStore == nil || username == "" {
		return nil
	}
	// Admins are always exempt.
	u, err := h.userStore.Get(username)
	if err != nil {
		// Fail closed (see checkDiskQuota for rationale).
		return fmt.Errorf("cannot verify quota for %q: %w", username, err)
	}
	if u.Role == models.RoleAdmin {
		return nil
	}
	q := u.Quota
	if !q.Enabled() {
		return nil
	}
	cur, err := h.usageOf(username)
	if err != nil {
		return err
	}
	if q.MaxVMs > 0 && cur.VMs+addVMs > int64(q.MaxVMs) {
		return fmt.Errorf("quota exceeded: %s has %d/%d VMs", username, cur.VMs, q.MaxVMs)
	}
	if q.MaxVCPUs > 0 && cur.VCPUs+addVCPUs > int64(q.MaxVCPUs) {
		return fmt.Errorf("quota exceeded: %s uses %d/%d vCPUs", username, cur.VCPUs, q.MaxVCPUs)
	}
	if q.MaxRAMMB > 0 && cur.RAMMB+addRAMMB > int64(q.MaxRAMMB) {
		return fmt.Errorf("quota exceeded: %s uses %d/%d MB RAM", username, cur.RAMMB, q.MaxRAMMB)
	}
	if q.MaxDiskGB > 0 && cur.Disk+addDiskGB > int64(q.MaxDiskGB) {
		return fmt.Errorf("quota exceeded: %s uses %d/%d GB disk", username, cur.Disk, q.MaxDiskGB)
	}
	return nil
}

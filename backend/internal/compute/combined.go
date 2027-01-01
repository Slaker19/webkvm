package compute

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"webkvm/internal/backupstore"
	"webkvm/internal/models"
	"webkvm/internal/netfile"
)

// Combined is a compute.Backend that runs a PRIMARY backend (KVM) plus
// an optional SECONDARY backend (LXD) side by side (v1.4 Fase 1). The
// read path (ListDomains, GetDomain) merges both; every instance-scoped
// operation is ROUTED to the backend that owns the instance, so a
// container operation lands on the LXD backend (returning
// ErrNotImplemented → 501 until implemented) instead of leaking a
// primary "domain not found".
//
// The secondary is never a hard dependency: if LXD is unreachable the
// caller simply wires Combined{primary} and behaviour is identical to
// KVM-only.
type Combined struct {
	Backend   // embedded interface: non-instance ops delegate to primary
	secondary Backend

	mu     sync.Mutex
	owners map[string]Backend // instance id -> owning backend
}

// NewCombined builds the merged backend. secondary may be nil (KVM-only).
func NewCombined(primary, secondary Backend) *Combined {
	return &Combined{Backend: primary, secondary: secondary, owners: map[string]Backend{}}
}

// Secondary exposes the optional secondary (Incus) backend, or nil —
// used by status/platform reporting to query the engine version
// without adding a ServerInfo() method to the Backend interface itself.
func (c *Combined) Secondary() Backend { return c.secondary }

// Cluster returns the secondary's cluster capabilities when it has them
// (Incus). The bool is false for KVM-only setups or non-cluster secondaries.
func (c *Combined) Cluster() (ClusterBackend, bool) {
	if c == nil || c.secondary == nil {
		return nil, false
	}
	cb, ok := c.secondary.(ClusterBackend)
	return cb, ok
}

// remember caches which backend owns an instance.
func (c *Combined) remember(id string, b Backend) {
	if b == nil {
		return
	}
	c.mu.Lock()
	c.owners[id] = b
	c.mu.Unlock()
}

// route returns the backend that owns id: a cached owner, else the
// secondary if it can resolve the instance, else the primary.
func (c *Combined) route(id string) Backend {
	c.mu.Lock()
	if b, ok := c.owners[id]; ok {
		c.mu.Unlock()
		return b
	}
	c.mu.Unlock()
	if c.secondary != nil {
		if _, err := c.secondary.GetDomain(id); err == nil {
			c.remember(id, c.secondary)
			return c.secondary
		}
	}
	return c.Backend
}

// ListDomains merges the primary's instances with the secondary's. A
// secondary failure is NON-FATAL: it must never hide KVM VMs or break
// the list if the container daemon is down mid-flight.
func (c *Combined) ListDomains() ([]models.VM, error) {
	return c.listDomains(false)
}

// ListBackupDomains refuses a partial inventory before backup rotation.
func (c *Combined) ListBackupDomains() ([]models.VM, error) {
	return c.listDomains(true)
}

func (c *Combined) listDomains(strict bool) ([]models.VM, error) {
	primary, err := c.Backend.ListDomains()
	if err != nil {
		return nil, err
	}
	for i := range primary {
		c.remember(primary[i].ID, c.Backend)
	}
	if c.secondary == nil {
		return primary, nil
	}
	extra, err := c.secondary.ListDomains()
	if err != nil {
		if strict {
			return nil, err
		}
		return primary, nil // degrade gracefully
	}
	for i := range extra {
		c.remember(extra[i].ID, c.secondary)
	}
	return append(primary, extra...), nil
}

// GetDomain searches the primary first, then the secondary, and updates the
// routing hint for callers of the legacy unscoped methods.
func (c *Combined) GetDomain(id string) (models.VM, error) {
	backend, vm, err := c.ResolveDomain(id, "")
	if err == nil {
		c.remember(id, backend)
	}
	return vm, err
}

// ResolveDomain returns the concrete backend and its canonical domain record
// without using the routing cache. An explicit hypervisor never falls back
// to the other backend. Callers authorizing a request must use the returned
// backend and VM ID for all operations on that target.
func (c *Combined) ResolveDomain(id, hv string) (Backend, models.VM, error) {
	switch hv {
	case "kvm":
		vm, err := c.Backend.GetDomain(id)
		return c.Backend, vm, err
	case "incus":
		if c.secondary == nil {
			return nil, models.VM{}, ErrNotFound
		}
		vm, err := c.secondary.GetDomain(id)
		return c.secondary, vm, err
	case "":
	default:
		return nil, models.VM{}, fmt.Errorf("unsupported hypervisor %q", hv)
	}

	vm, err := c.Backend.GetDomain(id)
	if err == nil {
		return c.Backend, vm, nil
	}
	if c.secondary == nil || hv == "kvm" {
		if isNotFound(err) {
			return nil, models.VM{}, errors.Join(ErrNotFound, err)
		}
		return nil, vm, err
	}
	extra, lerr := c.secondary.GetDomain(id)
	if lerr == nil {
		return c.secondary, extra, nil
	}
	if isNotFound(err) || isNotFound(lerr) {
		return nil, models.VM{}, errors.Join(ErrNotFound, err, lerr)
	}
	return nil, vm, err
}

// isNotFound reports whether a backend error means "no such instance".
// Both libvirt ("Domain not found") and Incus ("Instance not found") use
// this wording; a real outage keeps its original 500 instead of becoming a
// misleading 404.
func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") ||
		strings.Contains(msg, "no such") ||
		strings.Contains(msg, "does not exist")
}

// --- Instance-scoped operations: routed to the owning backend ---

// HasContainerBackend reports whether the Incus secondary is wired. The
// Settings flag alone is not proof: if the daemon socket is unreachable,
// main.go keeps the KVM-only backend and libvirt would ignore Type.
func (c *Combined) HasContainerBackend() bool { return c.secondary != nil }

// CreateDomain routes to the secondary backend when the request names
// an LXD image (or an explicit container type) — a container has no
// owner to route by yet. Without a secondary it is a clean 501.
func (c *Combined) CreateDomain(req models.CreateVMRequest) (models.VM, error) {
	if c.secondary != nil && (req.Image != "" || req.Type == "container") {
		req.Network = c.containerNetwork(req.Network)
	}
	if req.Image != "" || req.Type == "container" {
		if c.secondary == nil {
			return models.VM{}, ErrNotImplemented
		}
		vm, err := c.secondary.CreateDomain(req)
		if err == nil {
			c.remember(vm.ID, c.secondary)
		}
		return vm, err
	}
	return c.Backend.CreateDomain(req)
}

// containerNetwork gives the bridge behind a libvirt network. Incus knows
// nothing of the name libvirt has for it ("default"), only of its bridge
// ("virbr0"), and the network list shows both kinds together. A network that
// Incus has under the same name wins.
func (c *Combined) containerNetwork(name string) string {
	if name == "" {
		return name
	}
	nets, err := c.Backend.ListNetworks()
	if err != nil {
		return name
	}
	i := slices.IndexFunc(nets, func(n models.Network) bool {
		return n.Name == name && n.Backend == "libvirt" && n.Bridge != ""
	})
	if i < 0 || nets[i].Bridge == name {
		return name
	}
	if own, err := c.secondary.ListNetworks(); err == nil &&
		slices.ContainsFunc(own, func(n models.Network) bool { return n.Name == name }) {
		return name
	}
	return nets[i].Bridge
}

func (c *Combined) DomainExists(name string) (bool, error) {
	return c.route(name).DomainExists(name)
}

// ResolveDomainForUpdate returns the routed backend and its domain snapshot.
// Callers must authorize and update the canonical ID on the returned backend;
// another call through Combined could select a different backend for the ID.
func (c *Combined) ResolveDomainForUpdate(id string) (Backend, models.VM, error) {
	b := c.route(id)
	vm, err := b.GetDomain(id)
	return b, vm, err
}

func (c *Combined) UpdateDomain(id string, req models.UpdateVMRequest) (models.VM, error) {
	return c.route(id).UpdateDomain(id, req)
}
func (c *Combined) DeleteDomain(id string) error { return c.route(id).DeleteDomain(id) }
func (c *Combined) CloneDomain(id string, req models.CloneVMRequest) (models.VM, error) {
	b := c.route(id)
	if c.secondary != nil && b == c.secondary {
		req.Network = c.containerNetwork(req.Network)
	}
	return b.CloneDomain(id, req)
}
func (c *Combined) StartDomain(id string) error    { return c.route(id).StartDomain(id) }
func (c *Combined) ShutdownDomain(id string) error { return c.route(id).ShutdownDomain(id) }
func (c *Combined) ForceOffDomain(id string) error { return c.route(id).ForceOffDomain(id) }
func (c *Combined) RebootDomain(id string) error   { return c.route(id).RebootDomain(id) }
func (c *Combined) SuspendDomain(id string) error  { return c.route(id).SuspendDomain(id) }
func (c *Combined) ResumeDomain(id string) error   { return c.route(id).ResumeDomain(id) }
func (c *Combined) SetDomainAutostart(id string, enabled bool) error {
	return c.route(id).SetDomainAutostart(id, enabled)
}
func (c *Combined) GetDomainAutostart(id string) (bool, error) {
	return c.route(id).GetDomainAutostart(id)
}
func (c *Combined) SetBootDevice(id string, device string) error {
	return c.route(id).SetBootDevice(id, device)
}
func (c *Combined) GetBootDevice(id string) (string, error) {
	return c.route(id).GetBootDevice(id)
}
func (c *Combined) ValidateDomainDisks(id string) error {
	return c.route(id).ValidateDomainDisks(id)
}
func (c *Combined) GetDomainLog(id string, lines int) (string, error) {
	return c.route(id).GetDomainLog(id, lines)
}

func (c *Combined) AttachDisk(id string, req models.AttachDiskRequest) error {
	return c.route(id).AttachDisk(id, req)
}
func (c *Combined) DetachDisk(id, target string) error { return c.route(id).DetachDisk(id, target) }
func (c *Combined) DetachDiskConfigOnly(id, target string) error {
	return c.route(id).DetachDiskConfigOnly(id, target)
}
func (c *Combined) ChangeDiskBus(id, target, newBus string) error {
	return c.route(id).ChangeDiskBus(id, target, newBus)
}
func (c *Combined) UpdateDiskSource(id, target, source string, mediaOnly bool) error {
	return c.route(id).UpdateDiskSource(id, target, source, mediaOnly)
}
func (c *Combined) ResizeDomainDisk(ctx context.Context, id, target string, newSizeGB int64) (int64, error) {
	return c.route(id).ResizeDomainDisk(ctx, id, target, newSizeGB)
}
func (c *Combined) RunCloudInitReprovision(id string) error {
	return c.route(id).RunCloudInitReprovision(id)
}
func (c *Combined) AttachNetworkIface(id string, req models.AttachNetRequest) error {
	b := c.route(id)
	if c.secondary != nil && b == c.secondary {
		req.Network = c.containerNetwork(req.Network)
	}
	return b.AttachNetworkIface(id, req)
}
func (c *Combined) DetachNetworkIface(id, mac string) error {
	return c.route(id).DetachNetworkIface(id, mac)
}
func (c *Combined) DetachNetworkIfaceConfigOnly(id, mac string) error {
	return c.route(id).DetachNetworkIfaceConfigOnly(id, mac)
}
func (c *Combined) UpdateNetworkIface(id, oldMAC string, req models.UpdateNetIfaceRequest) error {
	b := c.route(id)
	if c.secondary != nil && b == c.secondary && req.Network != nil {
		name := c.containerNetwork(*req.Network)
		req.Network = &name
	}
	return b.UpdateNetworkIface(id, oldMAC, req)
}
func (c *Combined) AttachUSBDevice(id, vendorID, productID string) error {
	return c.route(id).AttachUSBDevice(id, vendorID, productID)
}
func (c *Combined) DetachUSBDevice(id, vendorID, productID string) error {
	return c.route(id).DetachUSBDevice(id, vendorID, productID)
}
func (c *Combined) AttachPCIDevice(id string, addresses []string) error {
	return c.route(id).AttachPCIDevice(id, addresses)
}
func (c *Combined) DetachPCIDevice(id, address string) error {
	return c.route(id).DetachPCIDevice(id, address)
}
func (c *Combined) AttachSharedFolder(id, hostPath, tag string, readOnly, shift bool) error {
	return c.route(id).AttachSharedFolder(id, hostPath, tag, readOnly, shift)
}
func (c *Combined) DetachSharedFolder(id, tag string) error {
	return c.route(id).DetachSharedFolder(id, tag)
}
func (c *Combined) AttachProxyDevice(id string, req models.AttachProxyRequest) error {
	return c.route(id).AttachProxyDevice(id, req)
}
func (c *Combined) DetachProxyDevice(id, name string) error {
	return c.route(id).DetachProxyDevice(id, name)
}

// ListHostPCIDevices is intentionally NOT overridden here: it's a
// host-level enumeration (not scoped to any one VM/instance), so it
// delegates through the embedded Backend to the primary (KVM) backend —
// same reasoning as ListHostUSBDevices above it.

func (c *Combined) CanonicalDomainID(id string) (string, error) {
	if backend, ok := c.route(id).(interface {
		CanonicalDomainID(string) (string, error)
	}); ok {
		return backend.CanonicalDomainID(id)
	}
	return id, nil
}

func (c *Combined) ListSnapshots(domainID string) ([]models.Snapshot, error) {
	return c.route(domainID).ListSnapshots(domainID)
}
func (c *Combined) CreateSnapshot(domainID string, req models.CreateSnapshotRequest) (models.Snapshot, error) {
	return c.route(domainID).CreateSnapshot(domainID, req)
}
func (c *Combined) DeleteSnapshot(domainID, snapID string) (int64, error) {
	return c.route(domainID).DeleteSnapshot(domainID, snapID)
}
func (c *Combined) SnapshotDiskVolumes(domainID string) ([]models.DiskVolumeRef, error) {
	return c.route(domainID).SnapshotDiskVolumes(domainID)
}
func (c *Combined) RevertSnapshot(domainID, snapID string) error {
	return c.route(domainID).RevertSnapshot(domainID, snapID)
}
func (c *Combined) ExportSnapshots(domainID string) (backupstore.SnapshotSet, error) {
	return c.route(domainID).ExportSnapshots(domainID)
}

func (c *Combined) GetVMMeta(uuid string) (models.VMMeta, error) {
	return c.route(uuid).GetVMMeta(uuid)
}
func (c *Combined) SetVMMeta(uuid string, meta models.VMMeta) error {
	return c.route(uuid).SetVMMeta(uuid, meta)
}
func (c *Combined) UpdateVMMeta(uuid string, upd models.VMMetaUpdate) (models.VMMeta, error) {
	return c.route(uuid).UpdateVMMeta(uuid, upd)
}
func (c *Combined) GetVNCInfo(id string) (GraphicsInfo, error) {
	return c.route(id).GetVNCInfo(id)
}

func (c *Combined) GetSPICEInfo(id string) (GraphicsInfo, error) {
	return c.route(id).GetSPICEInfo(id)
}
func (c *Combined) GetDomainIP(id string) string { return c.route(id).GetDomainIP(id) }
func (c *Combined) GetDomainXML(id string) (string, error) {
	return c.route(id).GetDomainXML(id)
}
func (c *Combined) GuestGetClipboard(id string) (string, error) {
	return c.route(id).GuestGetClipboard(id)
}
func (c *Combined) GetGuestInfo(id string) (GuestInfo, error) {
	return c.route(id).GetGuestInfo(id)
}
func (c *Combined) FSTrim(id string) (GuestFSTrimResult, error) {
	return c.route(id).FSTrim(id)
}
func (c *Combined) GuestExec(id, path string, args []string, timeoutSec int) (GuestExecResult, error) {
	return c.route(id).GuestExec(id, path, args, timeoutSec)
}
func (c *Combined) FSFreeze(id string, freeze bool) (int, error) {
	return c.route(id).FSFreeze(id, freeze)
}
func (c *Combined) FSFreezeStatus(id string) (string, error) {
	return c.route(id).FSFreezeStatus(id)
}
func (c *Combined) GuestSyncTime(id string) error {
	return c.route(id).GuestSyncTime(id)
}
func (c *Combined) GuestSetClipboard(id, text string) error {
	return c.route(id).GuestSetClipboard(id, text)
}
func (c *Combined) OpenSerialConsole(id string) (ConsoleStream, error) {
	return c.route(id).OpenSerialConsole(id)
}
func (c *Combined) SetUserPassword(id, user, password string) error {
	return c.route(id).SetUserPassword(id, user, password)
}

func (c *Combined) ExportDomain(ctx context.Context, id string, opts ExportBackupOptions, w io.Writer) (backupstore.ProducerResult, error) {
	return c.route(id).ExportDomain(ctx, id, opts, w)
}
func (c *Combined) ExportDomainOVA(ctx context.Context, id string, opts OVAOptions, w io.Writer) error {
	return c.route(id).ExportDomainOVA(ctx, id, opts, w)
}
func (c *Combined) EstimateExportSize(ctx context.Context, id string, compress bool) (int64, error) {
	return c.route(id).EstimateExportSize(ctx, id, compress)
}
func (c *Combined) EstimateOVASize(ctx context.Context, id string, target OVATarget) (int64, error) {
	return c.route(id).EstimateOVASize(ctx, id, target)
}
func (c *Combined) RemoveUnusedSeedISO(path string) (bool, error) {
	return c.Backend.RemoveUnusedSeedISO(path) // the local primary backend owns seed media
}

func (c *Combined) DeleteVMDiskFiles(volumes []models.DiskVolumeRef) (deleted []string, skipped []string, err error) {
	return c.Backend.DeleteVMDiskFiles(volumes)
}

func (c *Combined) ListIncusProfiles() ([]string, error) {
	if c.secondary != nil {
		return c.secondary.ListIncusProfiles()
	}
	return []string{}, nil
}

func (c *Combined) ListIncusImages() ([]models.IncusImageItem, error) {
	if c.secondary != nil {
		return c.secondary.ListIncusImages()
	}
	return []models.IncusImageItem{}, nil
}

func (c *Combined) PullIncusImage(ref string) error {
	if c.secondary != nil {
		return c.secondary.PullIncusImage(ref)
	}
	return ErrNotImplemented
}

func (c *Combined) DeleteIncusImage(fingerprint string) error {
	if c.secondary != nil {
		return c.secondary.DeleteIncusImage(fingerprint)
	}
	return ErrNotImplemented
}

// The image cache is an Incus daemon setting, so like every other
// Incus-only call it has to reach the secondary backend: the primary
// (libvirt) knows nothing about it.
func (c *Combined) GetIncusImagesVolume() (string, error) {
	if c.secondary != nil {
		return c.secondary.GetIncusImagesVolume()
	}
	return "", ErrNotImplemented
}

func (c *Combined) SetIncusImagesVolume(pool, volume string) error {
	if c.secondary != nil {
		return c.secondary.SetIncusImagesVolume(pool, volume)
	}
	return ErrNotImplemented
}

func (c *Combined) ListNetworks() ([]models.Network, error) {
	primaryNets, err := c.Backend.ListNetworks()
	if err != nil {
		return nil, err
	}
	if c.secondary != nil {
		if secNets, sErr := c.secondary.ListNetworks(); sErr == nil {
			primaryNets = append(primaryNets, secNets...)
		}
	}
	idx := make(map[string]int, len(primaryNets))
	deduped := make([]models.Network, 0, len(primaryNets))
	for _, n := range primaryNets {
		if i, ok := idx[n.Name]; ok {
			// The same bridge appears in both backends (Incus lists host
			// bridges as unmanaged). Prefer the entry WebKVM owns.
			if deduped[i].External && !n.External {
				deduped[i] = n
			}
			continue
		}
		idx[n.Name] = len(deduped)
		deduped = append(deduped, n)
	}
	lvBridges := map[string]bool{}
	for _, n := range deduped {
		if n.Backend == "libvirt" && n.Type == "network" && n.Bridge != "" && n.Bridge != n.Name {
			lvBridges[n.Bridge] = true
		}
	}
	if len(lvBridges) == 0 {
		return deduped, nil
	}
	out := make([]models.Network, 0, len(deduped))
	for _, n := range deduped {
		if (n.Type == "bridge" || n.Type == "") && n.External && n.Backend != "libvirt" && lvBridges[n.Name] {
			continue
		}
		out = append(out, n)
	}
	return out, nil
}

// CreateNetwork creates host/Linux bridges and libvirt networks on the
// primary backend, or delegates to Incus when req.Backend == "incus".
func (c *Combined) CreateNetwork(req models.CreateNetworkRequest) (models.Network, error) {
	if strings.EqualFold(strings.TrimSpace(req.Backend), "incus") {
		if c.secondary == nil {
			return models.Network{}, ErrNotImplemented
		}
		return c.secondary.CreateNetwork(req)
	}
	return c.Backend.CreateNetwork(req)
}

func (c *Combined) UpdateNetwork(name string, req models.UpdateNetworkRequest) (models.Network, error) {
	net, err := c.Backend.UpdateNetwork(name, req)
	if err != nil && errors.Is(err, ErrNetworkNotFound) && c.secondary != nil {
		return c.secondary.UpdateNetwork(name, req)
	}
	return net, err
}

func (c *Combined) DeleteNetwork(id string) error {
	err := c.Backend.DeleteNetwork(id)
	if err != nil && errors.Is(err, ErrNetworkNotFound) && c.secondary != nil {
		return c.secondary.DeleteNetwork(id)
	}
	return err
}

func (c *Combined) StartNetwork(name string) (models.Network, error) {
	net, err := c.Backend.StartNetwork(name)
	if err != nil && errors.Is(err, ErrNetworkNotFound) && c.secondary != nil {
		return c.secondary.StartNetwork(name)
	}
	return net, err
}

func (c *Combined) StopNetwork(name string) (models.Network, error) {
	net, err := c.Backend.StopNetwork(name)
	if err != nil && errors.Is(err, ErrNetworkNotFound) && c.secondary != nil {
		return c.secondary.StopNetwork(name)
	}
	return net, err
}

func (c *Combined) NetworkLeases(name string) ([]models.DHCPLease, error) {
	leases, err := c.Backend.NetworkLeases(name)
	if err == nil && len(leases) > 0 {
		return leases, nil
	}
	if c.secondary != nil {
		if secLeases, sErr := c.secondary.NetworkLeases(name); sErr == nil && len(secLeases) > 0 {
			return secLeases, nil
		}
	}
	return leases, err
}

func (c *Combined) ListStoragePools() ([]models.StoragePool, error) {
	// A primary (libvirt) failure is FATAL here, mirroring ListDomains
	// above. Swallowing it into an empty slice rendered the storage
	// page successfully with only the Incus pools: every libvirt pool —
	// where all VM disks, ISOs and backups live — silently vanished
	// from the UI with no error banner, which reads as "the pools were
	// deleted" rather than "libvirtd is down".
	primaryPools, err := c.Backend.ListStoragePools()
	if err != nil {
		return nil, err
	}
	if c.secondary != nil {
		if secPools, err := c.secondary.ListStoragePools(); err == nil {
			primaryPools = append(primaryPools, secPools...)
		}
	}
	// Each purpose of a disk is an independent pool with its own
	// name (mydisk-vdi in libvirt, mydisk-containers in Incus),
	// so same-name rows across backends no longer happen by design.
	// The dedupe stays as a safety net: keep the first occurrence
	// (primary wins) and drop later duplicates — a duplicate name
	// would crash the UI's keyed lists.
	//
	// The result is a NEW slice: reusing primaryPools[:0] would
	// rewrite the backing array a backend may still hold a reference
	// to (a cached pool list would be silently corrupted).
	seen := make(map[string]bool, len(primaryPools))
	deduped := make([]models.StoragePool, 0, len(primaryPools))
	for _, p := range primaryPools {
		if seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		deduped = append(deduped, p)
	}
	return deduped, nil
}

func (c *Combined) ListStorageVolumes(poolName string) ([]models.StorageVolume, error) {
	// Try primary (KVM) first
	vols, err := c.Backend.ListStorageVolumes(poolName)
	if err == nil {
		return vols, nil
	}
	// Fall back to secondary (Incus)
	if c.secondary != nil {
		if secVols, secErr := c.secondary.ListStorageVolumes(poolName); secErr == nil {
			return secVols, nil
		}
	}
	return nil, err
}

func (c *Combined) DeleteStorageVolume(poolName, volName string) error {
	err := c.Backend.DeleteStorageVolume(poolName, volName)
	if err == nil {
		return nil
	}
	if c.secondary != nil {
		if secErr := c.secondary.DeleteStorageVolume(poolName, volName); secErr == nil {
			return nil
		}
	}
	return err
}

func (c *Combined) CreateStoragePool(ctx context.Context, req models.CreatePoolRequest) (models.StoragePool, error) {
	if req.Purpose == PoolPurposeContainer || req.Purpose == "lxc" || strings.HasPrefix(req.Type, "incus-") || req.Type == "container" {
		if c.secondary != nil {
			return c.secondary.CreateStoragePool(ctx, req)
		}
		return models.StoragePool{}, ErrNotImplemented
	}
	return c.Backend.CreateStoragePool(ctx, req)
}

func (c *Combined) DeletePool(name string) error {
	// Pools of one disk live in exactly one backend each
	// (mydisk-vdi in libvirt, mydisk-containers in Incus). Probe
	// each side and delete the pool wherever it actually exists, so
	// no orphaned Incus (or libvirt) pool is left behind. Probing
	// also keeps one-side pools working: an Incus-only pool
	// (webkvm-incus) is never offered to the libvirt side, and a
	// libvirt-only pool never hits Incus.
	var firstErr error
	deleted := false
	probed := false
	attempt := func(b Backend) {
		if !c.poolLivesIn(b, name) {
			return // pool doesn't live in this backend
		}
		probed = true
		if err := b.DeletePool(name); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return
		}
		deleted = true
	}
	attempt(c.Backend)
	if c.secondary != nil {
		attempt(c.secondary)
	}
	if deleted {
		// One side is gone. A partial failure on the other side is
		// still reported so the operator can retry (the deleted side
		// then fails its probe and is skipped).
		return firstErr
	}
	if firstErr != nil {
		return firstErr
	}
	if !probed {
		// No backend recognized the pool. Rather than declaring it
		// missing, fall back to the historical blind delete: a pool
		// can exist while being invisible to the probe (a libvirt
		// pool with no filesystem target, an unreadable Incus
		// config), and refusing here would make it undeletable.
		err := c.Backend.DeletePool(name)
		if err == nil {
			return nil
		}
		if c.secondary != nil {
			if secErr := c.secondary.DeletePool(name); secErr == nil {
				return nil
			}
		}
		return err
	}
	return nil
}

// poolLivesIn reports whether the named pool belongs to this backend.
// GetPoolPath is the probe, with one caveat it must absorb: libvirt
// returns a real "pool has no filesystem path" error for pools whose
// XML carries no <target><path> (lvm/zfs), and that error still means
// the pool EXISTS here, and so does one whose server is off or that makes the
// disks itself. Only a genuine lookup miss counts as absent.
func (c *Combined) poolLivesIn(b Backend, name string) bool {
	_, err := b.GetPoolPath(name)
	return err == nil || errors.Is(err, ErrPoolDown) || errors.Is(err, ErrVolumesFixed) || strings.Contains(err.Error(), "no filesystem path")
}

// MoveDomainStorage routes the move to whichever backend owns the
// instance, then refuses the request when the destination pool belongs
// to the other one.
//
// This is the guard that keeps the two storage worlds apart. A libvirt
// VM cannot live in an Incus pool and a container cannot live in a
// libvirt disk pool; without the check the backend would be handed a
// pool name it has never heard of and would fail deep inside the move,
// possibly after copying gigabytes.
func (c *Combined) MoveDomainStorage(id, destPool string, onProgress func(pct float64, stage string), commit func([]models.VolumeRelocation) error) error {
	owner := c.route(id)
	if !c.poolLivesIn(owner, destPool) {
		return fmt.Errorf("%w: pool %q belongs to a different hypervisor", ErrCrossBackendMove, destPool)
	}
	return owner.MoveDomainStorage(id, destPool, onProgress, commit)
}

// MoveVolume routes by pool, requiring BOTH pools to live in the same
// backend for the same reason as above.
func (c *Combined) MoveVolume(srcPool, volName, destPool string, opts MoveVolumeOpts) error {
	for _, b := range c.backends() {
		if !c.poolLivesIn(b, srcPool) {
			continue
		}
		if !c.poolLivesIn(b, destPool) {
			return fmt.Errorf("%w: %q and %q are served by different hypervisors",
				ErrCrossBackendMove, srcPool, destPool)
		}
		return b.MoveVolume(srcPool, volName, destPool, opts)
	}
	return fmt.Errorf("storage pool %q not found", srcPool)
}

// backends lists the configured backends, primary first.
func (c *Combined) backends() []Backend {
	if c.secondary != nil {
		return []Backend{c.Backend, c.secondary}
	}
	return []Backend{c.Backend}
}

func (c *Combined) ImportDomain(tarPath, newName, poolName string, opts ImportOpts) (string, string, []string, error) {
	if isIncusBackupArchive(tarPath) && c.secondary != nil {
		// A native Incus backup carries a config (devices, privileged,
		// profiles, raw.*) that the daemon applies verbatim. Until that
		// config can be validated safely it is admin-only, unless WebKVM
		// generated it itself (vzdump conversion) (audit #3).
		if !opts.Admin && !opts.GeneratedConfig {
			return "", "", nil, fmt.Errorf("%w: importing a native container backup requires an administrator", ErrForbidden)
		}
		opts.Network = c.containerNetwork(opts.Network)
		return c.secondary.ImportDomain(tarPath, newName, poolName, opts)
	}
	return c.Backend.ImportDomain(tarPath, newName, poolName, opts)
}

func (c *Combined) GetPoolPath(name string) (string, error) {
	// Try Incus (secondary) first for container pools, then libvirt (primary)
	if c.secondary != nil {
		if path, err := c.secondary.GetPoolPath(name); err == nil {
			return path, nil
		}
	}
	return c.Backend.GetPoolPath(name)
}

func openArchiveLayers(tarPath string) (io.Reader, func(), error) {
	if err := netfile.Answers(tarPath, 5*time.Second); err != nil {
		return nil, nil, err
	}
	f, err := os.Open(tarPath)
	if err != nil {
		return nil, nil, err
	}
	closers := []func(){func() { _ = f.Close() }}
	cleanup := func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}
	var reader io.Reader = f
	for layers := 0; ; layers++ {
		br := bufio.NewReader(reader)
		head, _ := br.Peek(4)
		isGzip := len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b
		isZstd := len(head) >= 4 && head[0] == 0x28 && head[1] == 0xb5 && head[2] == 0x2f && head[3] == 0xfd
		if !isGzip && !isZstd {
			return br, cleanup, nil
		}
		if layers == 3 {
			cleanup()
			return nil, nil, errors.New("too many archive compression layers")
		}
		if isGzip {
			gz, err := gzip.NewReader(br)
			if err != nil {
				cleanup()
				return nil, nil, err
			}
			closers = append(closers, func() { _ = gz.Close() })
			reader = gz
		} else {
			dec, err := zstd.NewReader(br)
			if err != nil {
				cleanup()
				return nil, nil, err
			}
			closers = append(closers, dec.Close)
			reader = dec
		}
	}
}

// IsIncusBackupArchive reports whether tarPath looks like a native Incus
// instance backup rather than a KVM archive.
func IsIncusBackupArchive(tarPath string) bool {
	return isIncusBackupArchive(tarPath)
}

func isIncusBackupArchive(tarPath string) bool {
	r, cleanup, err := openArchiveLayers(tarPath)
	if err != nil {
		return false
	}
	defer cleanup()
	tr := tar.NewReader(r)
	for i := 0; i < 20; i++ {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		name := hdr.Name
		// Incus backup layout: backup/ prefix, or root-level backup.yaml + index.yaml.
		if strings.HasPrefix(name, "backup/") || name == "backup/index.yaml" || strings.HasPrefix(name, "backup/container") {
			return true
		}
		if name == "backup.yaml" || name == "index.yaml" {
			return true
		}
		if name == "domain.xml" {
			return false
		}
	}
	return false
}

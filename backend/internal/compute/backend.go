// Package compute is the neutral ComputeBackend abstraction (v1.4, Fase 0).
//
// Handlers talk ONLY to this interface — never to the hypervisor packages.
// KVMBackend is the KVM adapter (the only active backend today); an LXD
// adapter will join it in Fase 1. Types that used to leak out of
// internal/libvirt into api/* (ExportBackupOptions, OVAOptions, ImportOpts,
// the serial console session, …) are raised here and translated by the
// adapter. Zero behaviour change: KVM is the only backend, and the adapter
// is a thin delegation shim.
package compute

import (
	"context"
	"errors"
	"io"
	"strings"

	"webkvm/internal/backupstore"
	"webkvm/internal/libvirt"
	"webkvm/internal/models"
)

// Error sentinels raised from the hypervisor packages so handlers can
// classify errors without knowing which backend produced them.
var (
	// ErrDomainNotRunning is returned when an operation (e.g. serial
	// console) requires the instance to be running.
	ErrDomainNotRunning = errors.New("the VM is not running")
	// ErrIOMMUDisabled is returned when the host cannot use PCI passthrough.
	ErrIOMMUDisabled = errors.New("PCI passthrough requires IOMMU to be enabled on the host")
	// ErrNoSerialDevice is returned when the instance has no serial or
	// console device. It is terminal: retrying cannot make one appear,
	// so console callers must report it instead of waiting out a grace
	// period.
	ErrNoSerialDevice = errors.New("this VM has no serial console device; add one to its hardware to use the text console")
	// ErrDomainNotPaused is returned when a resume targets a VM that is
	// not paused.
	ErrDomainNotPaused = errors.New("the VM is not paused")
	// ErrDomainAlreadyPaused is returned when a suspend targets a VM that is
	// already paused.
	ErrDomainAlreadyPaused = errors.New("the VM is already paused")
	// ErrDomainAlreadyRunning is returned when a start targets a VM that
	// is already running.
	ErrDomainAlreadyRunning = errors.New("the VM is already running")
	// ErrDomainMustBeStoppedToRename is returned when a rename targets a
	// VM that is still running (libvirt only renames inactive domains).
	ErrDomainMustBeStoppedToRename = errors.New("the instance must be stopped to rename it")
	ErrSPICEUnavailable            = errors.New("SPICE is unavailable on the target host; choose VNC or no graphics")
	// ErrExistingDiskInUse is returned when attaching a disk already used by another VM.
	ErrExistingDiskInUse = errors.New("the selected disk is in use by another VM")
	// ErrCDROMLocked is returned when the guest does not let go of the disc.
	ErrCDROMLocked = libvirt.ErrCDROMLocked
	// ErrCDROMNeedsShutdown is returned when removing a CD drive from a running VM.
	ErrCDROMNeedsShutdown = errors.New("a CD drive cannot be removed while the VM is running: eject the ISO instead, or shut the VM down first")
	// ErrDeviceStillAttached is returned when a live device detach was accepted
	// by the hypervisor but the device remained in the running domain's live XML,
	// leaving the persistent configuration unchanged.
	ErrDeviceStillAttached = errors.New("the device is still attached to the running VM; the persistent configuration was not changed — reboot the VM or retry")
	// ErrDomainMustBeStoppedToClone is returned when a clone targets a
	// VM that is still running (its disk can't be safely copied while
	// QEMU holds the write lock).
	ErrDomainMustBeStoppedToClone = errors.New("the VM must be stopped to clone it (its disk cannot be safely copied while running)")
	ErrSnapshotAccessPolicy       = errors.New("snapshot restore would change the VM access policy")
	ErrSnapshotHasChildren        = errors.New("snapshot has children")
	// ErrSnapshotParentFirst is followed by the name of the older snapshot.
	ErrSnapshotParentFirst = errors.New("this snapshot was made with the VM on, over one made with it off; delete that one first")
	// ErrMemorySnapshotRequiresRunning is returned when a memory
	// snapshot is requested on a powered-off instance.
	ErrMemorySnapshotRequiresRunning = errors.New("a memory snapshot requires the VM to be running")
	// ErrDomainMustBeStoppedToMove is returned when a storage move
	// targets a running VM. libvirt can only relocate a disk under a
	// live domain through a block-copy job, which WebKVM does not
	// drive; copying the file underneath a running QEMU would corrupt
	// it, so the operation refuses instead of risking the data.
	ErrDomainMustBeStoppedToMove = errors.New("the VM must be stopped to move its storage (its disk cannot be safely copied while running)")
	// ErrSamePool is returned when a move's source and destination are
	// the same pool. Treated as an error rather than a no-op so the
	// caller learns the request was meaningless instead of seeing a
	// "success" that changed nothing.
	ErrSamePool = errors.New("the source and destination pools are the same")
	// ErrCrossBackendMove is returned when a move would cross the
	// libvirt/Incus boundary. Those pools hold different kinds of
	// object; going between them is a conversion (export + import),
	// not a move.
	ErrCrossBackendMove = errors.New("cannot move between a VM pool and a container pool; export and re-import instead")
	// ErrVolumeInUse is returned when a move targets a volume still
	// attached to a defined instance.
	ErrVolumeInUse = errors.New("the volume is attached to an instance; detach it or stop the instance first")
	// ErrVolumeHasDependents is returned when a move targets an image
	// other disks are layered on as linked clones. The dependency is
	// recorded inside each clone's own qcow2 header, so it is invisible
	// to the attachment check: the disk attached to the VM is the
	// overlay, never the image underneath. Moving the image away leaves
	// every clone unopenable.
	ErrVolumeHasDependents = errors.New("the volume is the backing file of one or more linked clones, which would stop working")
	// ErrDisksBusy is returned while a copy, a move or a merge has the disks
	// of the VM.
	ErrDisksBusy = errors.New("the disks of the VM are being copied, moved or merged; try again when that ends")
	// ErrHasLinkedClones is returned when running a VM would change the
	// contents of its linked clones. The error names them.
	ErrHasLinkedClones = errors.New("other disks, such as those of linked clones, are built on the disk of this VM and running it would damage them; delete them first")
	// ErrSourceAutostarts is returned when a linked clone is asked of a VM
	// that would start by itself.
	ErrSourceAutostarts = errors.New("this VM starts by itself (autostart or cluster), which would damage its linked clones; turn that off first or make a full clone")
	// ErrHasSnapshotsToMove is returned when moving the storage of a VM that
	// has snapshots.
	ErrHasSnapshotsToMove = errors.New("the VM has snapshots, which record where its disks are; delete them before moving its storage")
	// ErrInsufficientSpace is returned when the destination pool cannot
	// fit the data. Checked up front: discovering it halfway through
	// leaves a truncated file and a full disk.
	ErrInsufficientSpace = errors.New("not enough free space in the destination pool")
	// ErrNotImplemented is returned by backends for operations the
	// hypervisor does not support (Fase 1: most LXD methods). Handlers
	// map it to HTTP 501 Not Implemented.
	ErrNotImplemented = errors.New("this operation is not supported by the current hypervisor backend")

	// ErrNotFound is returned when an instance does not exist on any
	// backend. Handlers map it to a generic 404 instead of echoing the
	// hypervisor's internal error (SEG-6).
	ErrNotFound      = errors.New("instance not found")
	ErrImageNotFound = errors.New("image not found")

	// ErrForbidden is returned when a request asks for something the caller's
	// role does not allow (privileged containers, non-default profiles...).
	// Handlers map it to 403.
	ErrForbidden = errors.New("forbidden")
	// ErrNoPhysicalBridge is returned when the host has no physical Linux
	// bridge for automatic network selection. An explicitly named existing
	// Linux bridge (including NAT) is accepted; only the empty/default path
	// insists on shared Layer-2.
	ErrNoPhysicalBridge = errors.New("no network was chosen, and this host has no bridge on its LAN to use instead: choose a network, or make one under Networks")
	// ErrNetworkInUse is returned when a bridge still has a live
	// VM/container interface attached — the caller must detach it (or
	// stop/delete the instance) before the bridge itself can be deleted.
	// Handlers map it to HTTP 409, not 500: this is an expected, caller-
	// actionable guard, not an unexpected server failure.
	ErrNetworkInUse = errors.New("network is in use")
	// ErrNetworkNotFound is returned when the named bridge does not
	// exist. Handlers map it to HTTP 404, not 500.
	ErrNetworkNotFound = errors.New("bridge not found")
	// ErrNetworkManagedByDaemon is returned when a network is owned and
	// kept running by the hypervisor daemon (Incus), so it can only be
	// deleted, not stopped. Handlers map it to HTTP 409.
	ErrNetworkManagedByDaemon = errors.New("network is managed by the daemon")
	// ErrLeaseNotFound is returned by ReleaseNetworkLease when the given
	// (ip, mac) pair isn't in the bridge's current lease table — dhcp_release
	// itself can't tell a real release apart from a no-op (it just fires a
	// UDP packet and exits 0 either way), so the libvirt layer checks the
	// leasefile first. Handlers map it to HTTP 404.
	ErrLeaseNotFound = errors.New("lease not found")
	// ErrInstanceExists indicates that an instance name is already in use.
	ErrInstanceExists = errors.New("instance already exists")

	// ErrNotClustered is returned by cluster operations when the Incus
	// daemon is not a cluster member.
	ErrNotClustered = errors.New("incus is not clustered")
	// ErrMemberNotFound is returned when a named cluster member does not
	// exist. Handlers map it to 404 (or 400 for a create target).
	ErrMemberNotFound = errors.New("cluster member not found")
	// ErrMemberOffline is returned when an operation needs an online
	// cluster member and the named one is not. Handlers map it to 409.
	ErrMemberOffline = errors.New("cluster member is offline")
	// ErrNeedsStop is returned when moving a running instance without
	// live migration: it must be stopped first. Handlers map it to 409.
	ErrNeedsStop = errors.New("the instance must be stopped to move it without live migration")
	// ErrSameMember is returned when a move targets the member that
	// already hosts the instance. Handlers map it to 400/409.
	ErrSameMember = errors.New("the instance already runs on that cluster member")
	// ErrInvalidInput is returned when caller-supplied parameters fail validation.
	ErrInvalidInput = libvirt.ErrInvalidInput
	// ErrDeviceNotFound is returned when a requested device does not exist on the instance.
	ErrDeviceNotFound = libvirt.ErrDeviceNotFound
	// ErrConflict is returned when the change clashes with another device or instance.
	ErrConflict = errors.New("conflict")
	// ErrDeviceAlreadyExists is returned when attaching a named device whose name is already taken.
	ErrDeviceAlreadyExists = errors.New("device already exists")
)

// ExportBackupOptions controls a backup export stream.
type ExportBackupOptions struct {
	Compress    string // "gzip" (legacy) or "zstd" (default for new exports)
	ZstdLevel   int    // 1..22, default 19
	RepackDisks bool   // if true, run qemu-img convert -c on each disk first
}

// ImportOpts controls a domain restore from a backup archive.
type ImportOpts struct {
	Network   string // rewrites every <source network=…>; empty keeps the archive's
	VCPUs     int    // overrides <vcpu>; 0 keeps the archive's
	RAMMB     int    // overrides <memory>; 0 keeps it
	Autostart *bool  // nil keeps the hypervisor default
	// KeepMAC preserves the source MAC. False (the default) assigns a new
	// locally-administered one, so the copy can run beside the source
	// without the switch sending frames to the wrong port.
	KeepMAC    bool
	SourceSize int64 // compressed archive size (progress denominator)
	// Admin is true when the caller is an administrator. Native Incus
	// backups carry a config the daemon interprets (devices, privileged,
	// profiles), so they are admin-only (audit #3).
	Admin bool
	// Owner is the user the caller will assign the new VM to. Its snapshots
	// record it, or reverting to them would be refused.
	Owner string
	// GeneratedConfig marks an Incus archive whose backup.yaml was
	// generated by WebKVM itself (vzdump conversion), so it is safe to
	// import for non-admins.
	GeneratedConfig bool
	OnProgress      func(pct int, stage string, vars map[string]any)
	// OnArtifacts receives the files created by a successful KVM import and
	// a cleanup function to call only after deleting the imported domain.
	OnArtifacts func(pool string, names []string, cleanup func() error)
}

// MoveVolumeOpts tunes a volume move between pools.
type MoveVolumeOpts struct {
	// Kind is "disk" or "iso". The two live in different places and
	// have different in-use semantics, so the caller states which it
	// means rather than having the backend guess from the filename.
	Kind string
	// NewName renames the volume at the destination. Empty keeps the
	// current name.
	NewName string
	// KeepSource copies instead of moving, leaving the original in
	// place. The source is only unlinked after the destination is
	// fully written and verified.
	KeepSource bool
	OnProgress func(pct float64, stage string)
	// Commit runs the last step of the operation, after which the volume
	// is at the destination. If it fails without running it, or last does,
	// nothing has changed. A backend may ignore it.
	Commit func(last func() error) error
}

// OVATarget selects the OVA export flavor.
type OVATarget string

const (
	OVATargetVMware  OVATarget = "vmware"  // VirtualBox, VMware Workstation/ESXi
	OVATargetLibvirt OVATarget = "libvirt" // Proxmox, libvirt, GNOME Boxes, this app
)

// OVACompress is the compression applied to the surrounding OVA tar.
type OVACompress string

const (
	OVACompressZstd OVACompress = "zstd"
)

// OVAOptions controls an OVA export.
type OVAOptions struct {
	Target    OVATarget
	Compress  OVACompress
	ZstdLevel int
}

// GraphicsInfo describes a VM's display/VNC endpoint.
type GraphicsInfo struct {
	Type      string `json:"type"`
	Port      int    `json:"port"`
	WebSocket int    `json:"websocket,omitempty"`
	Host      string `json:"host"`
}

// GuestFilesystem is one mounted filesystem as reported from INSIDE
// the guest by the QEMU guest agent. The disk sizes WebKVM shows
// elsewhere are host-side qcow2 allocation; these are what the guest
// OS itself sees, which is the only way to answer "is /var full?".
type GuestFilesystem struct {
	Name       string `json:"name"`
	Mountpoint string `json:"mountpoint"`
	Type       string `json:"type"`
	TotalBytes int64  `json:"total_bytes"`
	UsedBytes  int64  `json:"used_bytes"`
	UsedPct    int    `json:"used_pct"`
}

// GuestNetworkInterface is one NIC as seen from inside the guest,
// with every address bound to it. The host only knows about DHCP
// leases, so statically-configured guests are invisible without this.
type GuestNetworkInterface struct {
	Name string   `json:"name"`
	MAC  string   `json:"mac,omitempty"`
	IPv4 []string `json:"ipv4,omitempty"`
	IPv6 []string `json:"ipv6,omitempty"`
}

// GuestOSInfo identifies the operating system running in the guest.
type GuestOSInfo struct {
	ID            string `json:"id,omitempty"`
	Name          string `json:"name,omitempty"`
	PrettyName    string `json:"pretty_name,omitempty"`
	Version       string `json:"version,omitempty"`
	VersionID     string `json:"version_id,omitempty"`
	KernelRelease string `json:"kernel_release,omitempty"`
	KernelVersion string `json:"kernel_version,omitempty"`
	Machine       string `json:"machine,omitempty"`
}

// GuestUser represents an active user session inside the guest.
type GuestUser struct {
	User      string  `json:"user"`
	LoginTime float64 `json:"login_time,omitempty"`
	Domain    string  `json:"domain,omitempty"`
}

// GuestTimezone represents timezone information from the guest.
type GuestTimezone struct {
	Zone   string `json:"zone,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

// GuestTrimmedPath represents one filesystem path trimmed during an fstrim operation.
type GuestTrimmedPath struct {
	Path    string `json:"path"`
	Trimmed int64  `json:"trimmed"`
	Minimum int64  `json:"minimum,omitempty"`
	Error   string `json:"error,omitempty"`
}

// GuestFSTrimResult summarizes the outcome of guest-fstrim across mounted filesystems.
type GuestFSTrimResult struct {
	Paths []GuestTrimmedPath `json:"paths"`
}

// GuestExecResult holds the outcome of executing a command in the guest.
type GuestExecResult struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	Exited   bool   `json:"exited"`
}

// GuestInfo bundles the guest-agent telemetry for one instance.
// Available=false with a populated Error means the agent isn't
// installed or isn't answering — an expected state, not a failure.
type GuestInfo struct {
	Available   bool                    `json:"available"`
	Error       string                  `json:"error,omitempty"`
	OS          *GuestOSInfo            `json:"os,omitempty"`
	Filesystems []GuestFilesystem       `json:"filesystems,omitempty"`
	Interfaces  []GuestNetworkInterface `json:"interfaces,omitempty"`
	Hostname    string                  `json:"hostname,omitempty"`
	Users       []GuestUser             `json:"users,omitempty"`
	Timezone    *GuestTimezone          `json:"timezone,omitempty"`
}

// SecretRef is a CIFS secret managed by the backend.
type SecretRef struct {
	PoolName   string `json:"pool_name"`
	SecretUUID string `json:"secret_uuid"`
	CreatedAt  int64  `json:"created_at"`
	LastUsedAt int64  `json:"last_used_at"`
}

// ConsoleStream is the neutral serial-console session. The adapter wraps
// the hypervisor's stream so handlers never touch libvirt types.
type ConsoleStream interface {
	Recv(buf []byte) (int, error)
	Send(b []byte) (int, error)
	Finish() error
	Free()
}

// ConsoleResizer is the ConsoleStream of a shell with a window size. A serial
// port has none.
type ConsoleResizer interface {
	Resize(cols, rows int) error
}

// Capabilities reports which features the active backend supports. A
// backend that does not implement a feature returns 501 from its
// handlers (Fase 1: LXD turns off OVA/VNC/USB/serial/cdrom/NoCloudISO/
// qemu-guest-agent).
type Capabilities struct {
	SupportsOVA             bool
	SupportsSnapshots       bool
	SupportsVNC             bool
	SupportsSerialConsole   bool
	SupportsUSB             bool
	SupportsNoCloudISO      bool
	SupportsQemuGuestAgent  bool
	SupportsNftPortForwards bool
}

// Backend is the full ComputeBackend seam (Fase 0). Every method is an
// instance/storage/network/backup OPERATION — the metric collectors and
// event loop are hypervisor infrastructure and deliberately NOT here
// (handlers keep a raw *libvirt.Connector for those).
type Backend interface {
	// --- Instance lifecycle ---
	ListDomains() ([]models.VM, error)
	GetDomain(id string) (models.VM, error)
	DomainExists(name string) (bool, error)
	CreateDomain(req models.CreateVMRequest) (models.VM, error)
	UpdateDomain(id string, req models.UpdateVMRequest) (models.VM, error)
	DeleteDomain(id string) error
	CloneDomain(id string, req models.CloneVMRequest) (models.VM, error)
	StartDomain(id string) error
	ShutdownDomain(id string) error
	ForceOffDomain(id string) error
	RebootDomain(id string) error
	SuspendDomain(id string) error
	ResumeDomain(id string) error
	SetDomainAutostart(id string, enabled bool) error
	GetDomainAutostart(id string) (bool, error)
	SetBootDevice(id string, device string) error
	GetBootDevice(id string) (string, error)
	ValidateDomainDisks(id string) error
	GetDomainLog(id string, lines int) (string, error)
	// ListIncusProfiles returns the profile names available on the Incus
	// backend (empty for KVM-only hosts).
	ListIncusProfiles() ([]string, error)
	// ListIncusImages returns available official and locally cached Incus images.
	ListIncusImages() ([]models.IncusImageItem, error)
	// PullIncusImage downloads and caches ref (e.g. "images:alpine/3.20")
	// in the local Incus image store WITHOUT creating any instance — it
	// requires no network/bridge at all, unlike instantiating a throwaway
	// container just to warm the cache.
	PullIncusImage(ref string) error
	// DeleteIncusImage deletes a cached image from the local Incus image store.
	DeleteIncusImage(fingerprint string) error
	// GetIncusImagesVolume reports the storage volume Incus caches its
	// downloaded images in, as "pool/volume". Empty means the default:
	// /var/lib/incus/images on the system disk, which is where the
	// cache silently grows on an install whose disks are elsewhere.
	GetIncusImagesVolume() (string, error)
	// SetIncusImagesVolume points the image cache at a custom volume in
	// pool, creating the volume if it does not exist. An empty pool
	// restores the default location.
	SetIncusImagesVolume(pool, volume string) error

	// --- Disks / devices / USB ---
	AttachDisk(id string, req models.AttachDiskRequest) error
	DetachDisk(id, target string) error
	DetachDiskConfigOnly(id, target string) error
	ChangeDiskBus(id, target, newBus string) error
	UpdateDiskSource(id, target, source string, mediaOnly bool) error
	ResizeDomainDisk(ctx context.Context, id, target string, newSizeGB int64) (int64, error)
	// RunCloudInitReprovision best-effort re-runs cloud-init inside a
	// running Linux guest via the QEMU guest agent, after a fresh
	// NoCloud seed ISO has been attached/swapped in. Fire-and-forget;
	// backends without a guest-exec channel (or for guests that don't
	// run cloud-init) return ErrNotImplemented.
	RunCloudInitReprovision(id string) error
	AttachNetworkIface(id string, req models.AttachNetRequest) error
	DetachNetworkIface(id, mac string) error
	DetachNetworkIfaceConfigOnly(id, mac string) error
	UpdateNetworkIface(id, oldMAC string, req models.UpdateNetIfaceRequest) error
	AttachUSBDevice(id, vendorID, productID string) error
	DetachUSBDevice(id, vendorID, productID string) error
	ListHostUSBDevices() ([]models.USBDevice, error)
	AttachPCIDevice(id string, addresses []string) error
	DetachPCIDevice(id, address string) error
	ListHostPCIDevices() ([]models.PCIIOMMUGroup, error)
	GetHostPCIPreflight() (models.PCIPreflightInfo, error)
	BindHostPCIDeviceVFIO(address string) error
	UnbindHostPCIDeviceVFIO(address string) error
	AttachSharedFolder(id, hostPath, tag string, readOnly, shift bool) error
	DetachSharedFolder(id, tag string) error
	AttachProxyDevice(id string, req models.AttachProxyRequest) error
	DetachProxyDevice(id, name string) error

	// --- Snapshots ---
	ListSnapshots(domainID string) ([]models.Snapshot, error)
	CreateSnapshot(domainID string, req models.CreateSnapshotRequest) (models.Snapshot, error)
	DeleteSnapshot(domainID, snapID string) (int64, error)
	SnapshotDiskVolumes(domainID string) ([]models.DiskVolumeRef, error)
	// RevertSnapshot refuses to restore a different VM access policy.
	RevertSnapshot(domainID, snapID string) error
	ExportSnapshots(domainID string) (backupstore.SnapshotSet, error)

	// --- Storage / pools / volumes / ISO ---
	ListStoragePools() ([]models.StoragePool, error)
	CreateStoragePool(ctx context.Context, req models.CreatePoolRequest) (models.StoragePool, error)
	UpdateStoragePool(ctx context.Context, name string, req models.UpdatePoolRequest) (models.StoragePool, error)
	DeletePool(name string) error
	RefreshPool(name string) error
	GetPoolPath(name string) (string, error)
	DiskPoolName() string
	ISOPoolName() string
	ListStorageVolumes(poolName string) ([]models.StorageVolume, error)
	GetStorageVolume(poolName, volName string) (models.StorageVolume, error)
	CreateStorageVolume(req models.CreateVolumeRequest) (models.StorageVolume, error)
	ResizeStorageVolume(poolName, volName string, newSizeGB int64) error
	DeleteStorageVolume(poolName, volName string) error
	VolumeExists(poolName, volName string) (bool, error)
	FindVolumeAttachments(poolName, volName string) ([]models.VolumeAttachment, error)
	// PathAttachments is the same for a file or a block device of the host,
	// whether or not it is in a pool.
	PathAttachments(path string) ([]models.VolumeAttachment, error)
	// PoolAttachments lists the disks and cdroms that instances have in a pool.
	// It works with its server off.
	PoolAttachments(name string) ([]models.VolumeAttachment, error)
	// StoragePathInUse checks domain definitions even if the file and volume
	// registry entry are absent.
	StoragePathInUse(poolName, volName, path string) (bool, error)
	FindZVolAttachments(zvolName string) ([]models.VolumeAttachment, error)
	// BackingDependents lists the images layered on top of this volume
	// as linked clones. Being unattached does not make a volume unused:
	// a clone records its backing file inside its own qcow2 header, so
	// FindVolumeAttachments cannot see the dependency — the disk the VM
	// has attached is the overlay, never the image underneath it.
	// Deleting or moving that image leaves every clone unopenable.
	BackingDependents(poolName, volName string) ([]string, error)
	// BackingDependentsOfPath answers the same question for a file that
	// is not a pool volume, such as an image cached outside any pool.
	BackingDependentsOfPath(path string) ([]string, error)
	GetISOs(poolName string) ([]models.ISOScanResult, error)
	RenameISO(oldName, newName, poolName string) error
	DeleteISO(name, poolName string) error
	// MoveDomainStorage relocates an instance's storage to another pool
	// of the SAME backend, reporting coarse progress through onProgress
	// (which may be nil). KVM calls commit after repointing the disks,
	// while all original files remain available for rollback.
	//
	// Cross-backend moves are deliberately absent: a libvirt VM and an
	// Incus container are not the same kind of object, and "moving" one
	// into the other's pool would be a conversion, not a move.
	MoveDomainStorage(id, destPool string, onProgress func(pct float64, stage string), commit func([]models.VolumeRelocation) error) error
	// MoveVolume relocates a single volume (a VM disk image or an ISO)
	// between two pools of the same backend.
	MoveVolume(srcPool, volName, destPool string, opts MoveVolumeOpts) error
	// DeleteVMDiskFiles removes only the supplied KVM volumes after safety checks.
	DeleteVMDiskFiles(volumes []models.DiskVolumeRef) (deleted []string, skipped []string, err error)
	// RemoveUnusedSeedISO checks live, persistent and snapshot references before
	// removing a server-generated seed ISO outside the storage pools.
	RemoveUnusedSeedISO(path string) (removed bool, err error)
	RefreshCIFSSecretIfNeeded(ctx context.Context, poolName string) (*SecretRef, error)

	// --- Networking ---
	ListNetworks() ([]models.Network, error)
	CreateNetwork(req models.CreateNetworkRequest) (models.Network, error)
	UpdateNetwork(name string, req models.UpdateNetworkRequest) (models.Network, error)
	DeleteNetwork(id string) error
	StartNetwork(name string) (models.Network, error)
	StopNetwork(name string) (models.Network, error)
	CheckVLANSupport(networkName string) (models.VlanSupport, error)
	NetworkLeases(name string) ([]models.DHCPLease, error)
	ReleaseNetworkLease(br, ip, mac string) error

	// --- Console / cloud-init / metadata ---
	OpenSerialConsole(id string) (ConsoleStream, error)
	SetUserPassword(id, user, password string) error
	GetVMMeta(uuid string) (models.VMMeta, error)
	SetVMMeta(uuid string, meta models.VMMeta) error
	UpdateVMMeta(uuid string, upd models.VMMetaUpdate) (models.VMMeta, error)
	GetVNCInfo(id string) (GraphicsInfo, error)
	GetSPICEInfo(id string) (GraphicsInfo, error)
	GetDomainIP(id string) string
	GetDomainXML(id string) (string, error)
	GuestGetClipboard(id string) (string, error)
	GuestSetClipboard(id, text string) error
	GetGuestInfo(id string) (GuestInfo, error)
	FSTrim(id string) (GuestFSTrimResult, error)
	GuestExec(id, path string, args []string, timeoutSec int) (GuestExecResult, error)
	FSFreeze(id string, freeze bool) (int, error)
	FSFreezeStatus(id string) (string, error)
	GuestSyncTime(id string) error

	// --- Backup / export / OVA / import ---
	ExportDomain(ctx context.Context, id string, opts ExportBackupOptions, w io.Writer) (backupstore.ProducerResult, error)
	ExportDomainOVA(ctx context.Context, id string, opts OVAOptions, w io.Writer) error
	EstimateExportSize(ctx context.Context, id string, compress bool) (int64, error)
	EstimateOVASize(ctx context.Context, id string, target OVATarget) (int64, error)
	ImportDomain(tarPath, newName, poolName string, opts ImportOpts) (string, string, []string, error)
	ImportOVA(ovaPath, newName, poolName string, opts ImportOpts) (string, string, error)
}

// BackendHelpers are hypervisor-agnostic predicates used by handlers
// (managed bridge/network naming, pool purposes). Kept here so api/*
// stops importing internal/libvirt for constants.
const (
	PoolPurposeDisk      = "disk"
	PoolPurposeISO       = "iso"
	PoolPurposeContainer = "container"
	// Backup/template pools are libvirt-side pools rooted at the
	// disk's /backups and /plantillas folders. They are neutral:
	// excluded from the KVM/LXC/ISO selectors, listed in the grid.
	PoolPurposeBackup   = "backup"
	PoolPurposeTemplate = "template"
)

// HasPurpose reports whether a pool's declared purpose carries the given
// nature. Membership, not equality: nothing writes multi-purpose pools
// anymore, but installations created before the per-purpose model still
// have registry rows like "iso,disk" or "disk,iso,container". Comparing
// those with == made them fail BOTH requireISOPool and requireDiskPool,
// so a pool the UI happily offered answered 400 to every upload. "lxc"
// is accepted as a legacy spelling of "container", matching
// frontend/src/lib/purpose.js.
func HasPurpose(purpose, nature string) bool {
	if nature == "lxc" {
		nature = PoolPurposeContainer
	}
	if purpose == "" {
		// An undeclared pool is a disk pool, same default as the UI.
		return nature == PoolPurposeDisk
	}
	for _, p := range strings.Split(purpose, ",") {
		p = strings.TrimSpace(p)
		if p == "lxc" {
			p = PoolPurposeContainer
		}
		if p == nature {
			return true
		}
	}
	return false
}

// IsManagedBridge reports whether a bridge name is WebKVM-managed.
// IsManagedNetwork reports whether a network id is WebKVM-managed.
// The KVM adapter binds the real predicates at startup (BindHelpers);
// until then (tests) they safely return false.
func IsManagedBridge(name string) bool {
	return isManagedBridge != nil && isManagedBridge(name)
}

func IsManagedNetwork(id string) bool {
	return isManagedNetwork != nil && isManagedNetwork(id)
}

var (
	isManagedBridge  func(string) bool
	isManagedNetwork func(string) bool
	inferPoolPurpose func(string) string
)

// BindHelpers wires the managed-name predicates (called at startup by
// the KVM adapter).
func BindHelpers(isBridge, isNetwork func(string) bool) {
	isManagedBridge = isBridge
	isManagedNetwork = isNetwork
}

// BindInferPoolPurpose wires the purpose inference so the api package
// can guess a pool's purpose without importing libvirt directly.
func BindInferPoolPurpose(fn func(string) string) {
	inferPoolPurpose = fn
}

// InferPoolPurpose guesses a pool's purpose from its name. Falls back to
// "disk" when nothing is bound (tests, or libvirt not yet connected).
func InferPoolPurpose(name string) string {
	if inferPoolPurpose != nil {
		return inferPoolPurpose(name)
	}
	return PoolPurposeDisk
}

// MemberInfo is the read-only view of one Incus cluster member. It
// contains no credentials.
type MemberInfo struct {
	Name          string   `json:"name"`
	URL           string   `json:"url"`
	Status        string   `json:"status"`
	Message       string   `json:"message"`
	Roles         []string `json:"roles"`
	Database      bool     `json:"database"`
	Architecture  string   `json:"architecture"`
	FailureDomain string   `json:"failure_domain"`
	Description   string   `json:"description"`
}

// ClusterBackend is an OPTIONAL extension of Backend implemented by
// backends that sit on a cluster (the Incus adapter). It is deliberately
// not part of Backend so KVM and test doubles keep compiling. Callers
// discover it with a type assertion, or through Combined.Cluster().
type ClusterBackend interface {
	// ClusterMembers lists the cluster members (empty when not clustered).
	ClusterMembers() ([]MemberInfo, error)
	// MoveInstance moves instance id to targetMember. live requests live
	// migration (containers need CRIU/stateful support); without it a
	// running instance is refused with ErrNeedsStop. Moving to the member
	// that already hosts it returns ErrSameMember.
	MoveInstance(ctx context.Context, id string, targetMember string, live bool) error
	// EvacuateMember evacuates a member; mode is "" (cluster default),
	// "stop", "migrate", "live-migrate"... as accepted by Incus.
	EvacuateMember(ctx context.Context, name string, mode string) error
	// RestoreMember restores a previously evacuated member.
	RestoreMember(ctx context.Context, name string) error
	// InstanceLocation returns the member currently hosting instance id.
	InstanceLocation(id string) (string, error)
}

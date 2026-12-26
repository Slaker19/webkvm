package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/audit"
	"webkvm/internal/compute"
	"webkvm/internal/ha"
	"webkvm/internal/libvirt"
	"webkvm/internal/models"
	"webkvm/internal/nodes"
)

// remoteLibvirtConnectTimeout bounds opening a remote libvirt connection.
const remoteLibvirtConnectTimeout = 15 * time.Second

// domainOperator is the subset of the compute.Backend seam used to act on a
// single instance, regardless of whether the target is KVM or Incus.
type domainOperator interface {
	StartDomain(id string) error
	ShutdownDomain(id string) error
	ForceOffDomain(id string) error
	RebootDomain(id string) error
	SuspendDomain(id string) error
	ResumeDomain(id string) error
	DeleteDomain(id string) error
	DeleteStorageVolume(pool, name string) error
	GetDomain(id string) (models.VM, error)
	GetVMMeta(id string) (models.VMMeta, error)
	ListSnapshots(domainID string) ([]models.Snapshot, error)
	GetDomainLog(id string, lines int) (string, error)
}

func (h *Handler) nodeForTarget(target string) (nodes.Node, bool) {
	if h.nodes == nil {
		return nodes.Node{}, false
	}
	list := h.nodes.List()
	for _, n := range list {
		if n.Name == target || n.ID == target {
			if n.IsSelf {
				// A remote entry that is this machine again (registered
				// before the control plane moved here): serve it locally,
				// never over SSH to ourselves.
				for _, l := range list {
					if l.IsLocal() {
						return l, true
					}
				}
			}
			return n, true
		}
	}
	return nodes.Node{}, false
}

// nodeURI resolves an enabled libvirt node (by name or ID) to its URI.
func (h *Handler) nodeURI(target string) (string, bool) {
	n, ok := h.nodeForTarget(target)
	if !ok || !n.Enabled || n.Driver() != nodes.BackendLibvirt {
		return "", false
	}
	if !libvirtURIUsable(n.URI) {
		return "", false
	}
	return n.URI, true
}

// operatorFor resolves the target of an instance operation. Incus nodes use
// the authenticated project-scoped API client; libvirt nodes use a connector.
// The returned release closes a remote client and is a no-op for local.
func (h *Handler) operatorFor(node string) (domainOperator, func(), error) {
	// A per-node clone already carries that node's backend: never reconnect.
	if h.isRemote() {
		return h.compute, func() {}, nil
	}
	if isLocalNode(node) {
		return h.compute, func() {}, nil
	}
	n, ok := h.nodeForTarget(node)
	if ok && n.IsLocal() {
		return h.compute, func() {}, nil
	}
	if !ok || !n.Enabled {
		return nil, nil, fmt.Errorf("node %q not found or disabled", node)
	}
	if n.Driver() == nodes.BackendIncus {
		// The release cancels the client context; the Incus client reuses it
		// for every request made through the operator.
		return h.openIncusNode(context.Background(), n, remoteIncusOperationTimeout)
	}
	c, err := h.openRemoteLibvirt(n)
	if err != nil {
		return nil, nil, err
	}
	return c, func() { c.Close() }, nil
}

// openRemoteLibvirt connects to a remote libvirt node with a bounded wait
// (libvirt's connect has no timeout) and never to a URI carrying options.
func (h *Handler) openRemoteLibvirt(n nodes.Node) (*libvirt.Connector, error) {
	if !libvirtURIUsable(n.URI) {
		return nil, fmt.Errorf("node %q has an unsafe libvirt URI; re-create it with a plain qemu+ssh URI", n.Name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteLibvirtConnectTimeout)
	defer cancel()
	return libvirt.NewRemoteConnectorContext(ctx, n.URI)
}

// isLocalNode reports whether the node selector refers to the local
// hypervisor: the empty string (a VM with no node badge), "local", or this
// machine's own hostname (what ListVMs stamps on local instances). A remote
// node can never share the hostname because the registry's local node owns
// that name.
func isLocalNode(node string) bool {
	return node == "" || node == "local" || node == localNodeName()
}

// isLocalTarget is isLocalNode plus registry resolution: a ?node= naming the
// self-duplicate entry (is_self, by id or name) is this server too, so the
// response gets the local node name and the Pacemaker annotation.
func (h *Handler) isLocalTarget(node string) bool {
	if isLocalNode(node) {
		return true
	}
	n, ok := h.nodeForTarget(node)
	return ok && n.IsLocal()
}

// rejectUnsupportedRemoteVMRoute is the guard for REGISTERED REMOTE INCUS
// endpoints (nodeDispatch calls it for them): their requests fall through to
// the local handlers, which resolve the remote operator themselves, so the
// list of routes must stay narrow. Remote libvirt nodes do not come through
// here: they get their own route tree (see remoteRouter).
func (h *Handler) rejectUnsupportedRemoteVMRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		node := r.URL.Query().Get("node")
		if isLocalNode(node) {
			next.ServeHTTP(w, r)
			return
		}
		target, found := h.nodeForTarget(node)
		if found && target.IsLocal() {
			// The local node addressed by its hostname/id (what vm.node
			// carries for local instances) is still local.
			next.ServeHTTP(w, r)
			return
		}
		// Any remote node (libvirt or Incus) is an administrator-only
		// surface. The per-VM ACL that requireVMOwnership applies matches
		// by name/id of a LOCAL domain and says nothing about a domain with
		// the same name on another node, so it must never authorize this.
		if _, role, _ := audit.FromRequest(r); role != models.RoleAdmin {
			jsonErr(w, http.StatusForbidden, "remote node access is restricted to administrators")
			return
		}
		if !found || !target.Enabled {
			jsonErr(w, http.StatusNotFound, fmt.Sprintf("node %q not found or disabled", node))
			return
		}

		path := strings.TrimPrefix(r.URL.Path, "/api/vms/")
		if i := strings.IndexByte(path, '/'); i >= 0 {
			path = path[i:]
		} else {
			path = "/"
		}
		allowed := false
		switch r.Method {
		case http.MethodGet:
			allowed = path == "/" || path == "/disks" || path == "/networks"
		case http.MethodDelete:
			allowed = path == "/"
		case http.MethodPost:
			allowed = path == "/start" || path == "/shutdown" || path == "/forceoff" || path == "/reboot" || path == "/suspend" || path == "/resume"
		}
		if !allowed {
			jsonErr(w, http.StatusNotImplemented, fmt.Sprintf("this operation is not yet supported for remote %s instances", target.Driver()))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// resolveMigrationNode maps a node selector ("", "local", hostname, name or
// ID) to its registry entry; the local node resolves to the registry's local
// entry.
func (h *Handler) resolveMigrationNode(sel string) (nodes.Node, bool) {
	if h.nodes == nil {
		return nodes.Node{}, false
	}
	if isLocalNode(sel) {
		for _, n := range h.nodes.List() {
			if n.IsLocal() {
				return n, true
			}
		}
		return nodes.Node{}, false
	}
	return h.nodeForTarget(sel)
}

// PreflightVMMigrate checks migration prerequisites before the user confirms:
// the destination has the networks of the VM and, for live migration, a CPU
// that can run it. It returns the same stable error codes as MigrateVM.
func (h *Handler) PreflightVMMigrate(w http.ResponseWriter, r *http.Request) {
	if err := h.requirePermission(r, "control_power"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	if h.rejectPacemakerManagedStrict(w, r, id, ha.KindKVM) {
		return
	}
	var req struct {
		Node          string `json:"node"`
		Live          bool   `json:"live"`
		SharedStorage bool   `json:"shared_storage"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Node == "" {
		jsonErr(w, http.StatusBadRequest, "destination node is required")
		return
	}
	var srcNode, dstNode nodes.Node
	var ok bool
	if h.isRemote() {
		srcNode = h.remote.node
	} else if srcNode, ok = h.resolveMigrationNode(r.URL.Query().Get("node")); !ok {
		jsonErrCode(w, http.StatusNotFound, "node_not_found", fmt.Sprintf("source node %q not found", r.URL.Query().Get("node")))
		return
	}
	sourceLocal := srcNode.IsLocal()
	destLocal := isLocalNode(req.Node)
	if dn, found := h.nodeForTarget(req.Node); found && dn.IsLocal() {
		destLocal = true
	}
	if !sourceLocal || !destLocal {
		if _, role, _ := audit.FromRequest(r); role != models.RoleAdmin {
			jsonErr(w, http.StatusForbidden, "migrating to or from a remote node is restricted to administrators")
			return
		}
	}
	if dstNode, ok = h.resolveMigrationNode(req.Node); !ok || !dstNode.Enabled || dstNode.Driver() != nodes.BackendLibvirt {
		jsonErrCode(w, http.StatusNotFound, "node_not_found", fmt.Sprintf("node %q not found", req.Node))
		return
	}
	if !srcNode.Enabled || srcNode.Driver() != nodes.BackendLibvirt {
		jsonErrCode(w, http.StatusNotFound, "node_not_found", fmt.Sprintf("source node %q not found or disabled", srcNode.Name))
		return
	}
	if srcNode.ID == dstNode.ID {
		jsonErrCode(w, http.StatusBadRequest, "same_node", "source and destination nodes are the same")
		return
	}
	if dstNode.Draining {
		jsonErrCode(w, http.StatusConflict, "target_draining", "destination node is draining")
		return
	}
	if h.libvirtPool == nil {
		jsonErrCode(w, http.StatusServiceUnavailable, "pool_unavailable", "remote libvirt connections are not initialized")
		return
	}
	err := h.libvirtPool.CheckMigrationNetworks(r.Context(), srcNode, dstNode, id)
	if err == nil && req.Live {
		err = h.libvirtPool.CheckLiveMigrationCPU(r.Context(), srcNode, dstNode, id)
	}
	if err != nil {
		var ne *libvirt.NodeError
		if errors.As(err, &ne) {
			writeNodeError(w, srcNode, err)
			return
		}
		writeMigrateError(w, err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]any{"ok": true, "live": req.Live})
}

// MigrateVM moves a VM to another cluster node. The destination is the
// request body's "node"; the source is the node the VM currently lives on
// (?node= query param, empty = local). Live migration requires the domain
// running and, without shared storage, uses block migration. Orchestrated by
// this process through Pool.MigrateDomain, in any direction.
func (h *Handler) MigrateVM(w http.ResponseWriter, r *http.Request) {
	if err := h.requirePermission(r, "control_power"); err != nil {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	// Same rule as the lifecycle handlers: a domain whose lifecycle belongs
	// to Pacemaker is never moved behind the cluster's back (local only), not
	// even inside a maintenance window: use POST /api/ha/workloads/…/move.
	if h.rejectPacemakerManagedStrict(w, r, id, ha.KindKVM) {
		return
	}
	var req struct {
		Node          string `json:"node"`
		Live          bool   `json:"live"`
		SharedStorage bool   `json:"shared_storage"`
	}
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Node == "" {
		jsonErr(w, http.StatusBadRequest, "destination node is required")
		return
	}
	if !req.Live && !req.SharedStorage {
		jsonErr(w, http.StatusBadRequest, "offline migration only moves the VM definition; set shared_storage=true only when both nodes see the disk paths")
		return
	}
	// Resolve both ends as registry nodes. A per-node clone (remote router)
	// is always the source; otherwise ?node= names it (empty = local).
	var srcNode, dstNode nodes.Node
	var ok bool
	if h.isRemote() {
		srcNode = h.remote.node
	} else if srcNode, ok = h.resolveMigrationNode(r.URL.Query().Get("node")); !ok {
		jsonErrCode(w, http.StatusNotFound, "node_not_found", fmt.Sprintf("source node %q not found", r.URL.Query().Get("node")))
		return
	}
	sourceLocal := srcNode.IsLocal()
	destLocal := isLocalNode(req.Node)
	if dn, found := h.nodeForTarget(req.Node); found && dn.IsLocal() {
		destLocal = true
	}
	// Migration moves a VM between hosts; anything that touches a remote
	// node is an administrator operation, whatever the caller's local
	// control_power permission or ownership of a same-named local VM.
	if !sourceLocal || !destLocal {
		if _, role, _ := audit.FromRequest(r); role != models.RoleAdmin {
			jsonErr(w, http.StatusForbidden, "migrating to or from a remote node is restricted to administrators")
			return
		}
	}
	if dstNode, ok = h.resolveMigrationNode(req.Node); !ok || !dstNode.Enabled || dstNode.Driver() != nodes.BackendLibvirt {
		jsonErrCode(w, http.StatusNotFound, "node_not_found", fmt.Sprintf("node %q not found", req.Node))
		return
	}
	if !srcNode.Enabled || srcNode.Driver() != nodes.BackendLibvirt {
		jsonErrCode(w, http.StatusNotFound, "node_not_found", fmt.Sprintf("source node %q not found or disabled", srcNode.Name))
		return
	}
	if srcNode.ID == dstNode.ID {
		jsonErrCode(w, http.StatusBadRequest, "same_node", "source and destination nodes are the same")
		return
	}
	if dstNode.Draining {
		jsonErrCode(w, http.StatusConflict, "target_draining", "destination node is draining")
		return
	}
	if h.libvirtPool == nil {
		jsonErrCode(w, http.StatusServiceUnavailable, "pool_unavailable", "remote libvirt connections are not initialized")
		return
	}
	// Capture the owner account before the source definition disappears so
	// the destination panel can have the same user after the move.
	carriedOwner := h.captureMigrationOwner(r.Context(), srcNode, id)
	withoutWriteTimeout(w) // the disks may travel too
	// Client-orchestrated: this process talks to both libvirtds, so any
	// direction works (remote->local included) with no node-to-node SSH.
	migrationErr := h.libvirtPool.MigrateDomain(r.Context(), srcNode, dstNode, id, req.Live, req.SharedStorage)
	if err := h.reconcileMigration(r.Context(), srcNode, dstNode, req.Live, migrationErr); err != nil {
		if errors.Is(err, libvirt.ErrMigrationUncertain) {
			slog.Error("vm_migration_uncertain", "vm_id", id, "from", srcNode.Name, "to", dstNode.Name, "err", err)
			writeMigrationConflict(w, err)
			return
		}
		var ne *libvirt.NodeError
		if errors.As(err, &ne) {
			writeNodeError(w, srcNode, err)
			return
		}
		slog.Warn("vm_migrate_failed", "vm_id", id, "from", srcNode.Name, "to", dstNode.Name, "err", err)
		if errors.Is(err, context.Canceled) {
			jsonErrCode(w, 499, "migration_cancelled", "the request was cancelled and the migration was aborted")
			return
		}
		if errors.Is(err, compute.ErrNotImplemented) || errors.Is(err, compute.ErrDomainNotRunning) ||
			errors.Is(err, compute.ErrDomainNotPaused) || errors.Is(err, compute.ErrDomainAlreadyPaused) ||
			errors.Is(err, compute.ErrDomainAlreadyRunning) {
			h.vmActionErr(w, err, nil)
			return
		}
		writeMigrateError(w, err)
		return
	}
	if carriedOwner != nil {
		syncCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
		if serr := h.restoreMigrationOwner(syncCtx, dstNode, carriedOwner); serr != nil {
			slog.Warn("vm_owner_sync_failed", "vm_id", id, "owner", carriedOwner.Username, "to", dstNode.Name, "err", serr)
		} else {
			slog.Info("vm_owner_synced", "vm_id", id, "owner", carriedOwner.Username, "to", dstNode.Name)
		}
		cancel()
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "vm.migrate", id, map[string]any{"to_node": dstNode.Name, "to_node_id": dstNode.ID, "live": req.Live, "shared_storage": req.SharedStorage}))
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "migrated", "node": dstNode.Name, "node_id": dstNode.ID})
}

// writeMigrateError answers with migrateErrorResponse and, in "subject", the
// disk or the network that it is about.
func writeMigrateError(w http.ResponseWriter, err error) {
	status, code, msg := migrateErrorResponse(err)
	body := map[string]string{"error": msg, "code": code}
	for _, known := range []error{libvirt.ErrMigrationDiskExists, libvirt.ErrMigrationNotShared, libvirt.ErrMigrationNoNetwork} {
		if _, subject, ok := strings.Cut(err.Error(), known.Error()+": "); ok && errors.Is(err, known) {
			body["subject"] = subject
		}
	}
	jsonResp(w, status, body)
}

// migrateErrorResponse turns a raw libvirt/QEMU migration failure into an
// HTTP status, a stable machine code and a short operator-facing message.
// The raw text (paths, daemon internals) is only logged, never returned.
func migrateErrorResponse(err error) (int, string, string) {
	if errors.Is(err, libvirt.ErrMigrationDiskExists) {
		return http.StatusConflict, "migration_dest_disk_exists",
			"The migration would overwrite a file: " + err.Error() + ". Check whose it is and rename or delete it on that node, or choose shared storage if both nodes use the same disks."
	}
	if errors.Is(err, libvirt.ErrMigrationNotShared) {
		return http.StatusConflict, "migration_not_shared",
			"A disk or an ISO is " + err.Error() + ". Both nodes need the same netfs pool (same server, export and path). Move the disk to one, eject the ISO, or migrate live without shared storage, which copies the disks."
	}
	if errors.Is(err, libvirt.ErrMigrationNoNetwork) {
		return http.StatusConflict, "migration_dest_network_missing",
			"The migration did not start: " + err.Error() + ". Create it there with the same name, or connect the VM to another network."
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "unsupported machine type"),
		strings.Contains(lower, "machine type") && strings.Contains(lower, "is not supported"),
		strings.Contains(lower, "cannot find suitable emulator"):
		return http.StatusConflict, "migration_dest_machine_unsupported",
			"The destination node's QEMU version does not support this VM's machine type or emulator. Use an older machine version (e.g. q35/i440fx) or align QEMU versions across nodes."
	case strings.Contains(lower, "node device not found"),
		strings.Contains(lower, "vfio"),
		strings.Contains(lower, "hostdev") && (strings.Contains(lower, "not found") || strings.Contains(lower, "cannot") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "in use")):
		return http.StatusConflict, "migration_hostdev_passthrough",
			"The VM has physical PCI/USB passthrough devices attached, which cannot be migrated or do not exist on the destination node. Detach the physical devices before migrating."
	case strings.Contains(lower, "security driver model"),
		strings.Contains(lower, "unable to set security context"),
		(strings.Contains(lower, "selinux") || strings.Contains(lower, "apparmor")) && (strings.Contains(lower, "denied") || strings.Contains(lower, "failed") || strings.Contains(lower, "unsupported")):
		return http.StatusConflict, "migration_security_label",
			"The destination node's security driver (SELinux or AppArmor) rejected the VM's security label or disk context. Check security confinement settings on the destination host."
	case strings.Contains(lower, "no space left on device"):
		return http.StatusConflict, "migration_dest_no_space",
			"The destination node ran out of disk space during migration. Free up space on the target storage pool and try again."
	case strings.Contains(lower, "virgl is not yet migratable"),
		strings.Contains(lower, "virgl") && strings.Contains(lower, "migrat"):
		return http.StatusConflict, "migration_virgl_not_migratable",
			"The VM has 3D acceleration enabled (virtio-vga-gl / virgl), which QEMU cannot live-migrate. Disable 3D acceleration in Hardware & Settings, or shut down the VM and migrate it offline."
	case strings.Contains(lower, "virtio-vga-gl"),
		(strings.Contains(lower, "opengl") || strings.Contains(lower, "egl")) &&
			(strings.Contains(lower, "not supported") || strings.Contains(lower, "disabled") || strings.Contains(lower, "failed to initialize")):
		return http.StatusConflict, "migration_dest_video_unsupported",
			"The destination node's QEMU does not support 3D/OpenGL video (virtio-vga-gl). Disable 3D acceleration in Hardware & Settings (use standard virtio/vga/qxl) or install qemu-system-gui/EGL on the destination."
	case strings.Contains(lower, "spice graphics are not supported"),
		strings.Contains(lower, "spicevmc"),
		strings.Contains(lower, "spice") && (strings.Contains(lower, "not supported") || strings.Contains(lower, "unsupported")):
		return http.StatusConflict, "migration_dest_spice_unsupported",
			"The destination node's QEMU does not support SPICE graphics or spicevmc channels. Switch the VM's display to VNC only in Hardware & Settings or install SPICE/qemu-system-gui on the destination."
	case strings.Contains(lower, "cpu is incompatible"),
		strings.Contains(lower, "host cpu does not provide required features"),
		strings.Contains(lower, "guest cpu is not compatible"),
		strings.Contains(lower, "guest cpu doesn't match specification"),
		strings.Contains(lower, "guest cpu does not match specification"),
		strings.Contains(lower, "unknown cpu model"),
		strings.Contains(lower, "baseline cpu"):
		return http.StatusConflict, "migration_dest_cpu_incompatible",
			"The VM's CPU model or flags are incompatible with the destination host CPU. Switch the CPU mode to a compatible model (e.g. qemu64) or shut down the VM before migrating."
	case strings.Contains(lower, "cannot get interface mtu"),
		strings.Contains(lower, "bridge") && strings.Contains(lower, "does not exist"),
		strings.Contains(lower, "network not found"),
		strings.Contains(lower, "cannot find bridge"):
		return http.StatusConflict, "migration_dest_network_missing",
			"A network bridge required by the VM does not exist on the destination node. Create the matching bridge there or update the VM's network interface."
	case strings.Contains(lower, "unable to find any master var store"),
		strings.Contains(lower, "ovmf") && (strings.Contains(lower, "not found") || strings.Contains(lower, "no such file")),
		strings.Contains(lower, "swtpm") || (strings.Contains(lower, "tpm") && (strings.Contains(lower, "not found") || strings.Contains(lower, "failed") || strings.Contains(lower, "unavailable"))):
		return http.StatusConflict, "migration_dest_firmware_missing",
			"UEFI (OVMF) or TPM (swtpm) firmware required by the VM is missing on the destination node. Install the required firmware packages on the destination."
	case strings.Contains(lower, "no storage pool with matching target path"),
		(strings.Contains(lower, "could not open") || strings.Contains(lower, "failed to open file")) && strings.Contains(lower, "no such file or directory"),
		strings.Contains(lower, "cannot access storage file"),
		strings.Contains(lower, "failed to create storage"):
		return http.StatusConflict, "migration_dest_storage_missing",
			"The destination node does not have the VM's disk or ISO at the same path. Move the disk to shared storage or eject local ISOs first, then try again."
	case strings.Contains(lower, "failed to get \"write\" lock"),
		strings.Contains(lower, "is another process using the image"),
		strings.Contains(lower, "permission denied") && (strings.Contains(lower, "qcow2") || strings.Contains(lower, "storage") || strings.Contains(lower, "image") || strings.Contains(lower, "blockdev")):
		return http.StatusConflict, "migration_storage_permission",
			"The destination node cannot open or lock the VM's disk image (permission denied or write lock held). Check shared storage permissions (libvirt-qemu:libvirt-qemu) and ensure no other VM is using the disk."
	case strings.Contains(lower, "offline migration requires a stopped vm"):
		return http.StatusConflict, "migration_offline_running",
			"Shut down the VM before migrating offline, or enable live migration while it is running."
	case strings.Contains(lower, "unsafe migration"),
		strings.Contains(lower, "migration may lead to data corruption"):
		return http.StatusConflict, "migration_unsafe_cache",
			"Live migration was blocked because a disk uses unsafe/writeback caching. Set disk cache to none or shut down the VM for offline migration."
	case strings.Contains(lower, "already exists") && (strings.Contains(lower, "domain") || strings.Contains(lower, "uuid")):
		return http.StatusConflict, "migration_dest_already_exists",
			"A VM with the same name or UUID already exists on the destination node."
	case strings.Contains(lower, "cannot allocate memory"),
		strings.Contains(lower, "not enough memory"),
		strings.Contains(lower, "insufficient memory"),
		strings.Contains(lower, "hugepages") && strings.Contains(lower, "not enough"):
		return http.StatusConflict, "migration_dest_no_memory",
			"The destination node does not have enough free RAM (or hugepages) to host this VM."
	case strings.Contains(lower, "cannot acquire state change lock"),
		strings.Contains(lower, "another operation is in progress"),
		strings.Contains(lower, "domain is already running a job"):
		return http.StatusConflict, "vm_busy", "The VM is busy with another operation. Wait for it to finish and try again."
	case strings.Contains(lower, "host key verification failed"),
		strings.Contains(lower, "remote host identification has changed"),
		strings.Contains(lower, "permission denied (publickey"),
		strings.Contains(lower, "cannot recv data"):
		return http.StatusBadGateway, "migration_ssh_auth_failed",
			"SSH authentication or host key verification failed between the source and destination nodes. Check /root/.ssh/known_hosts and authorized_keys on both hosts."
	case strings.Contains(lower, "unable to connect to server"),
		strings.Contains(lower, "connection refused"),
		strings.Contains(lower, "connection timed out"),
		strings.Contains(lower, "no route to host"),
		strings.Contains(lower, "name or service not known"):
		return http.StatusBadGateway, "migration_dest_unreachable",
			"The source node could not reach the destination node's migration port. Check that both nodes can reach each other (ports 49152-49215) and that no firewall blocks them."
	case strings.Contains(lower, "unsupported configuration:"):
		return http.StatusConflict, "migration_dest_unsupported_config",
			"The destination node's QEMU/libvirt rejected a device or configuration on this VM (such as video, graphics, sound, or controller). Check Hardware & Settings or install missing QEMU modules on the destination."
	case strings.Contains(lower, "job 'migration") && strings.Contains(lower, "failed"),
		strings.Contains(lower, "migration unexpectedly failed"),
		strings.Contains(lower, "broken pipe"):
		return http.StatusBadGateway, "migration_transfer_failed",
			"The migration data transfer was interrupted before completion. Check network stability between the nodes and try again."
	}
	return http.StatusInternalServerError, "migration_failed", "The migration failed. The VM was left on the source node; see the server log for details."
}

// Reconcile a lost migration reply without starting, deleting or moving anything.
func (h *Handler) reconcileMigration(ctx context.Context, src, dst nodes.Node, live bool, err error) error {
	var attempt *libvirt.MigrationAttemptError
	if !errors.As(err, &attempt) {
		return err
	}
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	moved, e := h.libvirtPool.MigrationAtDestination(check, src, dst, attempt.UUID, live)
	if e != nil {
		return errors.Join(e, err)
	}
	if !moved {
		return err
	}
	slog.Warn("vm_migration_reply_lost", "uuid", attempt.UUID, "destination", dst.Name, "err", err)
	return nil
}

func writeMigrationConflict(w http.ResponseWriter, err error) {
	var residual *libvirt.ResidualDefinitionError
	if errors.As(err, &residual) {
		jsonResp(w, http.StatusConflict, map[string]string{"code": "migration_location_unknown", "warning": "residual_definition", "running_node": residual.RunningNode, "residual_node": residual.ResidualNode, "error": residual.Error() + ". Verify both nodes before cleanup or retry. No definition was removed."})
		return
	}
	jsonErrCode(w, http.StatusConflict, "migration_location_unknown", "Cannot confirm the VM location. Check both nodes before starting or retrying.")
}

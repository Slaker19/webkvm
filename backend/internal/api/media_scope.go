package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"webkvm/internal/audit"
	"webkvm/internal/compute"
	"webkvm/internal/fsutil"
	"webkvm/internal/models"
	"webkvm/internal/netfile"
)

// mediaScope builds the libvirt-layer path scope for the caller. Admins may
// reference regular files outside the pools; everybody else is confined to
// the pools their ACL allows (audit #5/#7/#8). A forgotten call leaves the
// zero MediaScope, which is the restrictive default.
func (h *Handler) mediaScope(r *http.Request) models.MediaScope {
	user, role, _ := audit.FromRequest(r)
	if role == models.RoleAdmin {
		return models.MediaScope{Admin: true}
	}
	if user == "" || h.userStore == nil {
		return models.MediaScope{}
	}
	u, err := h.userStore.Get(user)
	if err != nil {
		return models.MediaScope{AllowedPools: map[string]bool{}}
	}
	canNest := u.HasPermission("nesting")
	set, all := poolAllowSet(u)
	if all {
		return models.MediaScope{CanNesting: canNest}
	}
	return models.MediaScope{AllowedPools: set, CanNesting: canNest}
}

// evalSymlinks resolves symlinks on THIS host's filesystem. A remote node's
// paths are never looked up locally (a same-named local path would answer for
// the wrong machine): they are compared lexically.
func (h *Handler) evalSymlinks(p string) (string, error) {
	if h.isRemote() {
		return "", errors.New("remote path")
	}
	// The path is compared as it is written if its server is off.
	if err := netfile.Answers(p, poolWait); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// poolWait is how long the server of a pool may take to answer.
const poolWait = 5 * time.Second

// poolNameOfPath returns the pool whose directory contains path (symlinks
// resolved on both sides).
func (h *Handler) poolNameOfPath(path string) (string, bool) {
	if h.compute == nil {
		return "", false
	}
	resolved, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	if real, rerr := h.evalSymlinks(resolved); rerr == nil {
		resolved = real
	}
	pools, err := h.compute.ListStoragePools()
	if err != nil {
		return "", false
	}
	for _, p := range pools {
		if p.Path == "" {
			continue
		}
		base := filepath.Clean(p.Path)
		if realBase, berr := h.evalSymlinks(base); berr == nil {
			base = filepath.Clean(realBase)
		}
		rel, rerr := filepath.Rel(base, resolved)
		if rerr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return p.Name, true
		}
	}
	return "", false
}

// resolveDiskSourceFile confines the source to known storage and resolves a
// local regular file. Remote paths belong to the node and are compared
// lexically.
func (h *Handler) resolveDiskSourceFile(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	safePath, err := h.validateDiskSourcePath(path)
	if err != nil {
		return "", err
	}
	if h.isRemote() || isBlockDevice(safePath) {
		return safePath, nil
	}
	regular, err := fsutil.ResolveRegular(safePath)
	if err != nil {
		return "", fmt.Errorf("source path %q is not a usable regular file", path)
	}
	return regular, nil
}

// authorizeDiskSource checks the canonical volume, independently of the VM
// and pool ACLs. Only unowned .iso files in pools designated for ISOs may be
// shared, and only when the destination exposes them as optical media.
func (h *Handler) authorizeDiskSource(r *http.Request, source string, optical func() bool) error {
	if source == "" {
		return nil
	}
	if _, role, _ := audit.FromRequest(r); role == models.RoleAdmin {
		return nil
	}
	pool, name, ok := h.resolveVolumeFromSource(source)
	if !ok || !h.poolVisibleTo(r, pool) {
		if altPool, found := h.poolNameOfPath(source); found {
			pool, name, ok = altPool, filepath.Base(source), true
		}
	}
	if !ok || !h.poolVisibleTo(r, pool) {
		return fmt.Errorf("%w: cannot identify an accessible storage volume for this source", compute.ErrForbidden)
	}
	if h.volumeOwners != nil && optical != nil && strings.EqualFold(filepath.Ext(name), ".iso") {
		if _, registered := h.volumeOwners.Get(pool, name); !registered {
			if purpose, found := h.lookupPoolPurpose(pool); found && compute.HasPurpose(purpose, compute.PoolPurposeISO) && optical() {
				return nil
			}
		}
	}
	allowed, err := h.requireVolumeAccess(r, pool, name)
	if err != nil {
		return fmt.Errorf("could not verify disk ownership: %w", err)
	}
	if !allowed {
		return fmt.Errorf("%w: access denied to this disk", compute.ErrForbidden)
	}
	return nil
}

func diskSourceAuthorizationError(w http.ResponseWriter, err error) {
	if errors.Is(err, compute.ErrForbidden) {
		jsonErr(w, http.StatusForbidden, err.Error())
		return
	}
	jsonErr(w, http.StatusBadGateway, err.Error())
}

// isBlockDevice reports whether path is a device of the host and not a file.
func isBlockDevice(path string) bool { return strings.HasPrefix(path, "/dev/") }

// blockVolume finds the pool volume, such as an iSCSI LUN, whose device is
// path. Any other device of the host is an error: it is not for VMs. The path
// is compared as it is, because the names that links lead to (/dev/sdc) change
// from one boot to the next.
func (h *Handler) blockVolume(path string) (pool, name string, err error) {
	pools, err := h.compute.ListStoragePools()
	if err != nil {
		return "", "", fmt.Errorf("could not validate source path: %w", err)
	}
	down := ""
	for _, p := range pools {
		if !strings.HasPrefix(p.Path, "/dev") {
			continue
		}
		if p.State != "active" {
			down = p.Name
			continue
		}
		vols, err := h.compute.ListStorageVolumes(p.Name)
		if err != nil {
			return "", "", fmt.Errorf("could not validate source path: %w", err)
		}
		for _, v := range vols {
			if v.Path == path {
				return p.Name, v.Name, nil
			}
		}
	}
	if down != "" {
		return "", "", fmt.Errorf("%w: pool %s", compute.ErrPoolDown, down)
	}
	return "", "", fmt.Errorf("source path %q is not a volume of a storage pool", path)
}

// diskSourceVolume identifies the only pool that could expose this path as
// a flat libvirt volume. An ancestor pool does not own files in subdirectories,
// and two pools with the same resolved target are ambiguous.
func (h *Handler) diskSourceVolume(path string) (pool, name string, err error) {
	if isBlockDevice(path) {
		return h.blockVolume(path)
	}
	pools, err := h.compute.ListStoragePools()
	if err != nil {
		return "", "", err
	}
	dir := filepath.Dir(path)
	for _, p := range pools {
		if p.Path == "" {
			continue
		}
		base := filepath.Clean(p.Path)
		if real, err := h.evalSymlinks(base); err == nil {
			base = real
		}
		if base != dir {
			continue
		}
		if pool != "" {
			return "", "", nil
		}
		pool = p.Name
	}
	return pool, filepath.Base(path), nil
}

// createUploadFile creates destPath as a NEW file (O_EXCL, never following a
// symlink out of its directory). An upload can therefore never replace an
// existing volume or ISO, including one attached to a running VM (audit #7).
func createUploadFile(destPath string, perm os.FileMode) (*os.File, error) {
	return fsutil.CreateExclusive(filepath.Dir(destPath), filepath.Base(destPath), perm)
}

// uploadCreateStatus maps a createUploadFile error to an HTTP status:
// 409 when the name is taken, 500 otherwise.
func uploadCreateStatus(err error) int {
	if errors.Is(err, os.ErrExist) {
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

// checkUploadDestination reserves paths referenced by a VM even when the
// file does not exist and libvirt has no volume entry for it.
func (h *Handler) checkUploadDestination(destPath, poolName string) error {
	inUse, err := h.compute.StoragePathInUse(poolName, filepath.Base(destPath), destPath)
	if err != nil {
		return fmt.Errorf("cannot verify whether the upload destination is in use: %w", err)
	}
	if inUse {
		return fmt.Errorf("upload destination is in use: %w", os.ErrExist)
	}
	return nil
}

// createUploadFileOverwriteExisting replaces a file only when it is a
// *ghost*: present on disk, unreferenced, and unknown to libvirt. Anything
// libvirt knows about is refused with 409.
func (h *Handler) createUploadFileOverwriteExisting(destPath, poolName string, perm ...os.FileMode) (*os.File, error) {
	mode := os.FileMode(0o666)
	if len(perm) > 0 {
		mode = perm[0]
	}
	if err := h.checkUploadDestination(destPath, poolName); err != nil {
		return nil, err
	}
	dst, err := createUploadFile(destPath, mode)
	if !errors.Is(err, os.ErrExist) {
		return dst, err
	}

	volName := filepath.Base(destPath)

	// Registered volume: never clobber in place.
	if _, gerr := h.compute.GetStorageVolume(poolName, volName); !errors.Is(gerr, compute.ErrVolumeNotFound) {
		return nil, err // unknown registry state: fail closed
	}

	if rerr := os.Remove(destPath); rerr != nil && !os.IsNotExist(rerr) {
		return nil, fmt.Errorf("remove stale upload %q: %w", volName, rerr)
	}
	return createUploadFile(destPath, mode)
}

// errSourceAttached is returned by checkSourceNotAttachedElsewhere.
type errSourceAttached struct{ msg string }

func (e errSourceAttached) Error() string { return e.msg }

// checkSourceNotAttachedElsewhere refuses a disk image already attached to a
// VM other than vmID: two writers on one qcow2/raw is silent corruption (and,
// for non-admins, a way to read another tenant's disk). Only what both VMs have
// in a CD-ROM drive, which cannot write, may be shared. Used by both CreateDisk
// and UpdateDisk so they cannot diverge.
func (h *Handler) checkSourceNotAttachedElsewhere(vmID, source string, optical, force bool) error {
	if source == "" {
		return nil
	}
	if h.isRemote() && !force {
		if _, _, ok := h.resolveVolumeFromSource(source); !ok {
			return errSourceAttached{"cannot verify that this disk is not attached to another VM on the remote node; retry with force to attach it anyway"}
		}
	}
	atts, err := h.compute.PathAttachments(source)
	if err != nil {
		return fmt.Errorf("cannot check whether another VM uses %s: %w", filepath.Base(source), err)
	}
	for _, a := range atts {
		if a.VMID != vmID && !(optical && a.Device == "cdrom") {
			return errSourceAttached{fmt.Sprintf("disk %s is already attached to VM %q (%s)", filepath.Base(source), a.VMName, a.Target)}
		}
	}
	return nil
}

// volumeAttachments says which VMs use a volume. Nobody uses one that does not
// exist. Any other error means that it is not known.
func (h *Handler) volumeAttachments(pool, vol string) ([]models.VolumeAttachment, error) {
	atts, err := h.compute.FindVolumeAttachments(pool, vol)
	if isNotFoundError(err) || errors.Is(err, compute.ErrNotImplemented) {
		return nil, nil
	}
	return atts, err
}

// refuseIfAttached answers that a volume is in use, or that it cannot be known
// now, and returns true.
func (h *Handler) refuseIfAttached(w http.ResponseWriter, what, pool, vol string) bool {
	atts, err := h.volumeAttachments(pool, vol)
	if err != nil {
		jsonErr(w, http.StatusConflict, fmt.Sprintf("cannot check whether a VM uses %s: %v", what, err))
		return true
	}
	return volumeInUse(w, what, atts)
}

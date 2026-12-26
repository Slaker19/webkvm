package libvirt

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"webkvm/internal/config"
	"webkvm/internal/diskstate"
	"webkvm/internal/fsutil"
	"webkvm/internal/libvirtbackup"
	"webkvm/internal/models"
	"webkvm/internal/safego"

	"libvirt.org/go/libvirt"
)

// ErrVolumeNotFound is returned when a storage volume (or ISO) lookup
// names a volume that does not exist (VIR_ERR_NO_STORAGE_VOL).
// Callers map it to HTTP 404, not 500.
var ErrVolumeNotFound = errors.New("storage volume not found")

// notFoundAsVolume wraps err with ErrVolumeNotFound when libvirt reports
// VIR_ERR_NO_STORAGE_VOL; any other error passes through with context.
func notFoundAsVolume(what string, err error) error {
	if errors.Is(err, libvirt.ERR_NO_STORAGE_VOL) {
		return fmt.Errorf("%w (%s): %v", ErrVolumeNotFound, what, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// deviceIDOf returns the stat(2) st_dev for path — the identifier
// storagePoolToModel uses to let callers tell "same underlying disk"
// pools apart from genuinely separate ones.
func deviceIDOf(path string) uint64 {
	return fsutil.DeviceID(path)
}

func (c *Connector) ListStoragePools() ([]models.StoragePool, error) {
	if err := c.ensureConnected(); err != nil {
		return nil, err
	}

	refs, err := c.poolRefs()
	if err != nil {
		return nil, err
	}
	result := make([]models.StoragePool, 0, len(refs))
	for _, ref := range refs {
		result = append(result, c.poolModel(ref))
	}
	return result, nil
}

// validPoolName rejects a pool name that isn't a safe single identifier
// — same reasoning as validBridgeName in internal/libvirt/network.go.
// Without this, req.Name flowed unvalidated all the way into
// smbCredentialsPath's filepath.Join(smbCredentialsDir, "smb-creds-"+name)
// for a self-managed authenticated SMB pool: a name like
// "../../root/.ssh/authorized_keys" would let CreateStoragePool write an
// admin-supplied file to an arbitrary path outside smbCredentialsDir
// (filepath.Join collapses ".." segments) — a real path/file-write
// injection, not just a CodeQL false positive like most of the other
// go/path-injection alerts in this codebase.
var poolNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func validPoolName(name string) bool {
	return name != "." && name != ".." && poolNameRE.MatchString(name)
}

func (c *Connector) CreateStoragePool(ctx context.Context, req models.CreatePoolRequest) (models.StoragePool, error) {
	if !validPoolName(req.Name) {
		return models.StoragePool{}, fmt.Errorf("invalid pool name %q — use letters, digits, '_', '-' or '.', starting with a letter or digit", req.Name)
	}
	if err := c.ensureConnected(); err != nil {
		return models.StoragePool{}, err
	}

	poolType := req.Type
	if poolType == "" {
		poolType = "dir"
	}

	// netfs (NFS/anonymous-CIFS) pools: libvirt's own netfs pool driver
	// mounts the share itself, no manual /etc/fstab or systemd mount
	// unit required — this works fine since there's no auth to carry.
	// An AUTHENTICATED CIFS pool is different: libvirt's netfs driver
	// has no supported way to carry CIFS credentials at all (its <auth>
	// element only accepts "chap"/iscsi and "ceph" — see smb_mount.go),
	// so WebKVM mounts it itself via a systemd .mount unit and then
	// defines a plain "dir" pool on top of the already-mounted path.
	selfManagedSMB := poolType == "netfs" && strings.EqualFold(req.SourceFormat, "cifs") && req.SourceUsername != ""
	if (poolType == "netfs" || poolType == "iscsi") && !c.isRemote() {
		// Using a server that is off takes minutes, with libvirt waiting.
		format, port := req.SourceFormat, ""
		if poolType == "iscsi" {
			format = "iscsi"
			if req.SourcePort > 0 {
				port = strconv.Itoa(req.SourcePort)
			}
		}
		if err := serverAnswers(ctx, format, req.SourceHost, port); err != nil {
			return models.StoragePool{}, err
		}
	}
	if selfManagedSMB {
		// The unit is named after the path and the credentials after the pool:
		// mounting would replace those of what is already there, and undoing it
		// would unmount that.
		smbCreateMu.Lock()
		defer smbCreateMu.Unlock()
		if pool, err := c.storage().LookupStoragePoolByName(req.Name); err == nil {
			_ = pool.Free()
			return models.StoragePool{}, fmt.Errorf("pool %q already exists", req.Name)
		}
		if path := filepath.Clean(req.Path); hasMountUnit(path) || diskstate.New().Mounted(path) {
			return models.StoragePool{}, fmt.Errorf("%w: %s", diskstate.ErrMountExists, path)
		}
		if err := mountSMBShare(req.Name, req.SourceHost, req.SourceDir, req.Path, req.SourceUsername, req.SourcePassword); err != nil {
			return models.StoragePool{}, fmt.Errorf("smb mount: %w", err)
		}
		poolType = "dir"
	}

	targetIQN := req.SourceDevice
	if targetIQN == "" {
		targetIQN = req.SourceIQN
	}
	req.SourceDevice = targetIQN

	if poolType == "iscsi" && req.Path == "" {
		req.Path = "/dev/disk/by-path"
	}

	hasCHAPAuth := poolType == "iscsi" && req.SourceUsername != "" && req.SourcePassword != ""
	if hasCHAPAuth {
		chapChange.Lock()
		defer chapChange.Unlock()
		if existing, err := c.pool(req.Name); err == nil {
			existing.Free()
			return models.StoragePool{}, fmt.Errorf("pool %q already exists", req.Name)
		} else if !isNoPool(err) {
			return models.StoragePool{}, err
		}
		ref, err := defineCHAPSecret(ctx, c, req.Name, targetIQN, req.SourceUsername, req.SourcePassword)
		if err != nil {
			return models.StoragePool{}, fmt.Errorf("define chap secret: %w", err)
		}
		req.SecretUUID = ref.SecretUUID
	}

	if poolType == "dir" && req.Path != "" {
		if strings.Contains(req.Path, "..") {
			return models.StoragePool{}, fmt.Errorf("invalid pool path: traversal not allowed")
		}
		if err := c.filesAnswer(req.Path); err != nil {
			return models.StoragePool{}, err
		}
		if err := os.MkdirAll(req.Path, 0755); err != nil {
			return models.StoragePool{}, fmt.Errorf("create pool directory %q: %w", req.Path, err)
		}
	}

	// Sanitize the path/name. xmlEscape handles the rest.
	xmlStr, err := buildPoolXML(poolType, req)
	if err != nil {
		if selfManagedSMB {
			_ = unmountSMBShare(req.Name, req.Path)
		}
		if hasCHAPAuth {
			_ = unsetCHAPSecret(ctx, c, req.Name)
		}
		return models.StoragePool{}, err
	}

	defer c.poolsChanged()
	pool, err := c.storage().StoragePoolDefineXML(xmlStr, 0)
	if err != nil {
		if selfManagedSMB {
			_ = unmountSMBShare(req.Name, req.Path)
		}
		if hasCHAPAuth {
			_ = unsetCHAPSecret(ctx, c, req.Name)
		}
		if _, other, conflict := strings.Cut(err.Error(), "source conflict with pool: "); conflict {
			return models.StoragePool{}, fmt.Errorf("%w: %s", ErrPoolSourceInUse, strings.Trim(other, "')"))
		}
		return models.StoragePool{}, fmt.Errorf("define pool: %w", err)
	}
	defer pool.Free()

	if err := pool.Build(0); err != nil {
		if poolType != "iscsi" {
			pool.Undefine()
			if selfManagedSMB {
				_ = unmountSMBShare(req.Name, req.Path)
			}
			if hasCHAPAuth {
				_ = unsetCHAPSecret(ctx, c, req.Name)
			}
			return models.StoragePool{}, fmt.Errorf("build pool: %w", err)
		}
	}

	if err := pool.Create(0); err != nil {
		pool.Undefine()
		if selfManagedSMB {
			_ = unmountSMBShare(req.Name, req.Path)
		}
		if hasCHAPAuth {
			_ = unsetCHAPSecret(ctx, c, req.Name)
		}
		return models.StoragePool{}, fmt.Errorf("create pool: %w", err)
	}

	// Otherwise every ISO/disk in it becomes unreachable after a reboot.
	if err := pool.SetAutostart(true); err != nil {
		slog.Warn("pool_autostart_failed", "pool", req.Name, "err", err)
	}

	purpose := req.Purpose
	if purpose == "" {
		purpose = InferPoolPurpose(req.Name)
	}
	if c.purposes != nil {
		if err := c.purposes.Set(req.Name, purpose); err != nil {
			// Pool is created; purpose save failure is a soft
			// problem. Don't roll back the secret for it.
			return models.StoragePool{}, fmt.Errorf("save purpose: %w", err)
		}
	}

	return c.storagePoolToModel(pool)
}

// SetPoolPurpose retags an existing pool.
//
// The purpose is deliberately NOT part of the libvirt pool XML: it
// lives in pool-purposes.json, which is why this is a metadata write
// and not the undefine+redefine dance UpdateStoragePool needs for a
// source change. The pool keeps running, its volumes are untouched,
// and nothing has to be migrated.
//
// The pool is looked up first so retagging a name that does not exist
// fails loudly instead of quietly seeding an orphan entry that
// InferPoolPurpose would later contradict.
func (c *Connector) SetPoolPurpose(name, purpose string) error {
	if err := c.ensureConnected(); err != nil {
		return err
	}
	if _, err := c.poolNamed(name); err != nil {
		return err
	}
	if c.purposes == nil {
		return fmt.Errorf("pool purpose store unavailable")
	}
	return c.purposes.Set(name, purpose)
}

// UpdateStoragePool handles the supported subset of pool updates.
// Today this is intentionally narrow: CIFS secret rotation and
// retagging the pool's purpose. Changing the pool's path/source is not
// supported in this revision because it requires undefine+redefine on
// a live pool, which is unsafe while volumes are mounted. Return 400
// for unsupported fields so callers learn the limit quickly.
func (c *Connector) UpdateStoragePool(ctx context.Context, name string, req models.UpdatePoolRequest) (models.StoragePool, error) {
	if err := c.ensureConnected(); err != nil {
		return models.StoragePool{}, err
	}

	if req.Path != nil || req.SourceHost != nil || req.SourcePort != nil || req.SourceDevice != nil || req.SourceIQN != nil || req.SourceDir != nil || req.SourceFormat != nil {
		return models.StoragePool{}, fmt.Errorf(
			"updating path/source is not supported; create a new pool and migrate volumes")
	}

	// A purpose-only update is the common case (retagging a pool from
	// the UI) and must not fall through into the CIFS/CHAP reauth path
	// below, which would reject plain pools.
	if req.Purpose != nil {
		if err := c.SetPoolPurpose(name, *req.Purpose); err != nil {
			return models.StoragePool{}, err
		}
		if !req.CifsNeedsReauth && !req.ChapNeedsReauth && req.SourceUsername == nil {
			return c.storagePoolToModelByName(name)
		}
	}

	// Reauth path: caller is asking us to (re)create the libvirt
	// secret for this pool. We need username+password together.
	hasUser := req.SourceUsername != nil
	hasPass := req.SourcePassword != nil
	if hasUser != hasPass {
		return models.StoragePool{}, fmt.Errorf(
			"auth requires both username and password")
	}

	if hasUser && *req.SourceUsername == "" {
		return models.StoragePool{}, fmt.Errorf("source_username cannot be empty when reauthing")
	}

	if ref, err := c.poolNamed(name); err != nil {
		return models.StoragePool{}, err
	} else if _, own := ownSMBUnit(ref.path); own && hasUser && extractPoolType(ref.xml) == "dir" {
		if err := changeSMBLogin(ctx, ref, *req.SourceUsername, *req.SourcePassword); err != nil {
			return models.StoragePool{}, err
		}
		if ref.active {
			if err := c.RefreshPool(name); err != nil {
				return models.StoragePool{}, err
			}
		}
		return c.storagePoolToModelByName(name)
	}

	// Look up the existing pool to make sure it's a CIFS or iSCSI pool before
	// we touch libvirt secrets.
	pool, err := c.pool(name)
	if err != nil {
		return models.StoragePool{}, fmt.Errorf("lookup pool: %w", err)
	}
	xmlDesc, _ := pool.GetXMLDesc(0)
	pType := extractPoolType(xmlDesc)
	if pType != "netfs" && pType != "iscsi" {
		pool.Free()
		return models.StoragePool{}, fmt.Errorf("reauth only supported for netfs or iscsi pools (got %q)", pType)
	}
	format := extractPoolFormatFromXML(xmlDesc)
	if pType == "netfs" && format != "cifs" {
		pool.Free()
		return models.StoragePool{}, fmt.Errorf("reauth only supported for cifs pools (got format %q)", format)
	}
	pool.Free()

	// Refuse if the pool is currently running — libvirt cannot
	// redefine a pool while it's active, and we don't want to
	// silently tear down users' mounts.
	if p, err := c.storage().LookupStoragePoolByName(name); err == nil {
		if info, err := p.GetInfo(); err == nil && info.State == libvirt.STORAGE_POOL_RUNNING {
			p.Free()
			return models.StoragePool{}, fmt.Errorf(
				"pool is running; stop it before reauthing to avoid mount disruption")
		} else if p != nil {
			p.Free()
		}
	}

	// Resolve credentials. If the caller provided them, use them.
	// Otherwise, fall back to the values from the pool's existing
	// XML.
	user := ""
	pass := ""
	if hasUser {
		user = *req.SourceUsername
		pass = *req.SourcePassword
	} else {
		return models.StoragePool{}, fmt.Errorf(
			"reauth without credentials cannot recover the password; send source_username and source_password")
	}

	if pType == "iscsi" {
		return c.rotateCHAP(name, user, pass)
	}
	ref, err := defineCIFSSecret(ctx, c, name, "cifs-"+name, user, pass)
	if err != nil {
		return models.StoragePool{}, fmt.Errorf("cifs secret rotation: %w", err)
	}
	secretUUID := ref.SecretUUID

	p, err := c.storage().LookupStoragePoolByName(name)
	if err != nil {
		return models.StoragePool{}, fmt.Errorf("lookup pool for redefine: %w", err)
	}
	poolXML, _ := p.GetXMLDesc(0)
	p.Free()

	req2 := models.CreatePoolRequest{
		Name:           name,
		Type:           pType,
		Path:           extractPoolPath(poolXML),
		SourceHost:     extractSourceHost(poolXML),
		SourcePort:     extractSourcePort(poolXML),
		SourceDevice:   extractSourceDevice(poolXML),
		SourceDir:      extractSourceDir(poolXML),
		SourceFormat:   format,
		SourceUsername: user,
		SecretUUID:     secretUUID,
	}
	newXML, err := buildPoolXML(pType, req2)
	if err != nil {
		return models.StoragePool{}, err
	}
	defer c.poolsChanged()
	if _, err := c.storage().StoragePoolDefineXML(newXML, 0); err != nil {
		return models.StoragePool{}, fmt.Errorf("redefine pool with new secret: %w", err)
	}

	if p3, err := c.storage().LookupStoragePoolByName(name); err == nil {
		defer p3.Free()
		return c.storagePoolToModel(p3)
	}
	return c.storagePoolToModelByName(name)
}

// storagePoolToModelByName is a fallback for when storagePoolToModel
// already had its pool freed (used after a redefine).
func (c *Connector) storagePoolToModelByName(name string) (models.StoragePool, error) {
	ref, err := c.poolNamed(name)
	if err != nil {
		return models.StoragePool{}, err
	}
	return c.poolModel(ref), nil
}

// RefreshCIFSSecretIfNeeded re-creates the libvirt secret for a
// pool that lost it (e.g. libvirtd reinstall). Returns the
// existing ref if it still exists in libvirt, or an error if the
// caller needs to re-supply credentials (we cannot recover the
// password from anywhere we don't store it).
func (c *Connector) RefreshCIFSSecretIfNeeded(ctx context.Context, poolName string) (*SecretRef, error) {
	if c.cfg == nil {
		return nil, fmt.Errorf("cifs: no config")
	}
	ref, err := lookupCIFSSecretRef(c.cfg.DataDir, poolName)
	if err != nil {
		return nil, err
	}
	if ref == nil {
		return nil, fmt.Errorf("cifs: no on-disk mapping for %q", poolName)
	}
	// Verify the secret still exists in libvirt.
	conn := c.Get()
	if conn == nil {
		return nil, fmt.Errorf("libvirt not connected")
	}
	if s, err := conn.LookupSecretByUUIDString(ref.SecretUUID); err == nil && s != nil {
		s.Free()
		return ref, nil
	}
	return nil, fmt.Errorf("cifs: libvirt secret %q missing for pool %q; reauth required", ref.SecretUUID, poolName)
}

// lookupVolRefreshing attempts to find a volume by name in the pool. If the
// initial lookup fails, it refreshes the pool (best-effort) and retries once,
// in case the volume was recently created externally (such as domain snapshot
// overlay files) and libvirt's in-memory cache is stale.
func (c *Connector) lookupVolRefreshing(pool *libvirt.StoragePool, volName string) (*libvirt.StorageVol, error) {
	vol, err := pool.LookupStorageVolByName(volName)
	if err == nil {
		return vol, nil
	}
	// Best-effort refresh to re-sync libvirt's in-memory volume cache with disk.
	if rerr := c.rescan(pool); rerr == nil {
		if retryVol, retryErr := pool.LookupStorageVolByName(volName); retryErr == nil {
			return retryVol, nil
		}
	}
	return nil, err
}

// poolPurposeAllowsMedia reports whether a pool's purpose string (possibly a
// comma list, empty = disk) designates ISO or disk images.
func poolPurposeAllowsMedia(purpose string) bool {
	if strings.TrimSpace(purpose) == "" {
		return true
	}
	for _, p := range strings.Split(purpose, ",") {
		switch strings.TrimSpace(p) {
		case PoolPurposeISO, PoolPurposeDisk:
			return true
		}
	}
	return false
}

// mediaRoots returns the directories a non-admin caller may reference media
// from: the filesystem paths of the ISO/disk pools the scope allows, plus the
// default WebKVM pools (which exist even when libvirt is unreachable).
func (c *Connector) mediaRoots(scope models.MediaScope) []string {
	allowed := func(name string) bool {
		return scope.AllowedPools == nil || scope.AllowedPools[name]
	}
	var roots []string
	connected := c.storage() != nil
	if connected {
		if pools, err := c.ListStoragePools(); err == nil {
			for _, p := range pools {
				if p.Path != "" && p.State != PoolUnavailable && allowed(p.Name) && poolPurposeAllowsMedia(p.Purpose) {
					roots = append(roots, p.Path)
				}
			}
		}
	}
	if c.cfg != nil {
		if allowed(config.ISOPoolName) {
			roots = append(roots, c.cfg.ISOPoolPath())
		}
		if allowed(config.DiskPoolName) {
			roots = append(roots, c.cfg.DiskPoolPath())
		}
	}
	return roots
}

// resolveMediaPath resolves an ISO or disk image name to an absolute filesystem path.
// If media is already an absolute path, it verifies that the file exists and is readable.
// If media is a relative filename, it searches configured storage pools (prioritizing ISO pools).
// It returns an error if the media is not found or if multiple pools match (strict mode).
//
// Confinement (audit #5/#7/#8): the backend runs as root and libvirt relabels
// whatever file ends up in the domain XML, so an absolute path is only
// honoured when it canonicalises (EvalSymlinks) to a regular file inside a
// storage pool the caller may use. Admins (scope.Admin) may additionally
// reference regular files outside the pools; device nodes, sockets and
// directories are refused for everybody.
func (c *Connector) resolveMediaPath(media string, scope models.MediaScope) (string, error) {
	if media == "" {
		return "", nil
	}
	cleanMedia := filepath.Clean(media)
	if strings.Contains(cleanMedia, "..") || strings.Contains(media, "..") {
		return "", fmt.Errorf("invalid media path: traversal not allowed")
	}
	if filepath.IsAbs(cleanMedia) {
		if err := c.filesAnswer(cleanMedia); err != nil {
			return "", err
		}
		stat, err := os.Stat(cleanMedia)
		if err != nil {
			return "", fmt.Errorf("media file %q not found or inaccessible: %w", cleanMedia, err)
		}
		if stat.IsDir() {
			return "", fmt.Errorf("media path %q is a directory, expected an image file", cleanMedia)
		}
		if scope.Admin {
			real, err := fsutil.ResolveRegular(cleanMedia)
			if err != nil {
				return "", fmt.Errorf("media path %q rejected: %w", cleanMedia, err)
			}
			return real, nil
		}
		real, err := fsutil.ResolveInRoots(cleanMedia, c.mediaRoots(scope))
		if err != nil {
			return "", fmt.Errorf("media path %q rejected: %w", cleanMedia, err)
		}
		return real, nil
	}

	if strings.ContainsAny(media, "/\\") {
		return "", fmt.Errorf("relative media path must not contain path separators")
	}

	// Media is a relative name / filename. Search available storage pools.
	all, _ := c.ListStoragePools()
	var pools []models.StoragePool
	var down []string
	for _, p := range all {
		switch {
		case scope.AllowedPools != nil && !scope.AllowedPools[p.Name]:
		case p.State == PoolUnavailable:
			down = append(down, p.Name)
		default:
			pools = append(pools, p)
		}
	}

	var matches []string
	var matchPools []string

	// Pass 1: search pools designated for ISOs
	for _, p := range pools {
		if p.Purpose == PoolPurposeISO && p.Path != "" {
			if strings.Contains(p.Path, "..") {
				continue
			}
			target := filepath.Join(p.Path, filepath.Base(media))
			if strings.Contains(target, "..") {
				continue
			}
			if rel, err := filepath.Rel(p.Path, target); err != nil || strings.HasPrefix(rel, "..") || rel == ".." {
				continue
			}
			if stat, err := os.Stat(target); err == nil && !stat.IsDir() {
				matches = append(matches, target)
				matchPools = append(matchPools, p.Name)
			}
		}
	}

	// Pass 2: if not found in ISO pools, search all other pools with a filesystem path
	if len(matches) == 0 {
		for _, p := range pools {
			if p.Purpose != PoolPurposeISO && p.Path != "" {
				if strings.Contains(p.Path, "..") {
					continue
				}
				target := filepath.Join(p.Path, filepath.Base(media))
				if strings.Contains(target, "..") {
					continue
				}
				if rel, err := filepath.Rel(p.Path, target); err != nil || strings.HasPrefix(rel, "..") || rel == ".." {
					continue
				}
				if stat, err := os.Stat(target); err == nil && !stat.IsDir() {
					matches = append(matches, target)
					matchPools = append(matchPools, p.Name)
				}
			}
		}
	}

	// Pass 3: fallback to default ISO pool path if no matches from pools list
	if len(matches) == 0 && c.cfg != nil && c.cfg.ISOPoolPath() != "" {
		basePath := c.cfg.ISOPoolPath()
		if !strings.Contains(basePath, "..") {
			target := filepath.Join(basePath, filepath.Base(media))
			if !strings.Contains(target, "..") {
				if rel, err := filepath.Rel(basePath, target); err == nil && !strings.HasPrefix(rel, "..") && rel != ".." {
					if stat, err := os.Stat(target); err == nil && !stat.IsDir() {
						matches = append(matches, target)
						matchPools = append(matchPools, config.ISOPoolName)
					}
				}
			}
		}
	}

	if len(matches) == 1 {
		real, rerr := fsutil.ResolveRegular(matches[0])
		if rerr == nil && !scope.Admin && !fsutil.InRoots(real, c.mediaRoots(scope)) {
			rerr = fsutil.ErrOutsideRoots
		}
		if rerr != nil {
			return "", fmt.Errorf("media file %q rejected: %w", media, rerr)
		}
		return real, nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("ambiguous media name %q found in multiple storage pools (%s); specify the full path",
			media, strings.Join(matchPools, ", "))
	}
	if len(down) > 0 {
		return "", poolDown("pool "+strings.Join(down, ", "), fmt.Errorf("media file %q is not in the others", media))
	}
	return "", fmt.Errorf("media file %q not found in any storage pool", media)
}

func (c *Connector) GetStorageVolume(poolName, volName string) (models.StorageVolume, error) {
	if err := c.ensureConnected(); err != nil {
		return models.StorageVolume{}, err
	}

	pool, err := c.pool(poolName)
	if err != nil {
		return models.StorageVolume{}, fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()

	vol, err := c.lookupVolRefreshing(pool, volName)
	if err != nil {
		return models.StorageVolume{}, notFoundAsVolume("lookup volume", err)
	}
	defer vol.Free()

	return volumeToModel(vol, poolName)
}

// VolumeExists reports whether a volume named volName already exists in
// poolName, without building the model.
// Used by the appliance deploy pre-flight so a deployment whose target
// filename is already taken is rejected before downloading the image.
func (c *Connector) VolumeExists(poolName, volName string) (bool, error) {
	if err := c.ensureConnected(); err != nil {
		return false, err
	}
	if poolName == "" || volName == "" {
		return false, fmt.Errorf("empty pool or volume name")
	}
	pool, err := c.pool(poolName)
	if err != nil {
		return false, fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()

	vol, err := c.lookupVolRefreshing(pool, volName)
	if errors.Is(err, libvirt.ERR_NO_STORAGE_VOL) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lookup volume: %w", err)
	}
	vol.Free()
	return true, nil
}

func (c *Connector) ListStorageVolumes(poolName string) ([]models.StorageVolume, error) {
	if err := c.ensureConnected(); err != nil {
		return nil, err
	}

	pool, err := c.pool(poolName)
	if err != nil {
		return nil, fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()

	// Keep libvirt's volume cache current: files created or removed by another
	// node on a shared pool are invisible until refreshed.
	if err := c.rescan(pool); err != nil {
		return nil, fmt.Errorf("refresh volume inventory: %w", err)
	}
	vols, err := pool.ListAllStorageVolumes(0)
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}

	// Build a name -> UUID map for snapshot classification. Longest
	// names first so "<vm>-1" doesn't shadow "<vm>". Callers only see
	// the result of classifyVolume; the raw VM map is internal.
	vms, err := c.snapshotClassifierVms()
	if err != nil {
		// Non-fatal: if we can't list domains, just skip the snapshot
		// classification and return plain volumes.
		vms = nil
	}
	// Listings are best effort. CreateDomain repeats the disk usage check
	// and refuses reuse if it cannot complete the scan.
	used, _ := c.diskSourcesInUse()

	result := make([]models.StorageVolume, 0, len(vols))
	for i := range vols {
		// The disks of a running VM while a backup copies them.
		if name, nerr := vols[i].GetName(); nerr == nil && strings.HasPrefix(name, libvirtbackup.StagingPrefix) {
			vols[i].Free()
			continue
		}
		// A dir-purpose pool nested inside another pool's own directory
		// (e.g. an ISO pool whose path lives under a disk pool's path)
		// shows up here as a directory-typed "volume" — never a real
		// disk file, so it can't be resized/deleted/attached as one.
		// Skip anything that isn't a plain file or a block device (iSCSI
		// LUN, LVM volume) before it ever reaches the UI's volume pickers.
		if info, ierr := vols[i].GetInfo(); ierr == nil && info.Type != libvirt.STORAGE_VOL_FILE && info.Type != libvirt.STORAGE_VOL_BLOCK {
			vols[i].Free()
			continue
		}
		v, err := c.classifyVolume(&vols[i], poolName, vms)
		vols[i].Free()
		if err != nil {
			for j := i + 1; j < len(vols); j++ {
				vols[j].Free()
			}
			return nil, fmt.Errorf("incomplete volume inventory: %w", err)
		}
		v.InUse = used.contains(v)
		result = append(result, v)
	}
	return result, nil
}

// snapshotClassifierVms returns a slice of {name, uuid} entries for
// every domain known to libvirt, sorted by name length descending so
// "<vm>-1" is tried before "<vm>" and the longest matching prefix
// wins. Used internally by ListStorageVolumes to detect which
// volumes are internal qcow2 snapshots of which VM.
type vmClassifier struct {
	name string
	uuid string
}

func (c *Connector) snapshotClassifierVms() ([]vmClassifier, error) {
	conn := c.Get()
	if conn == nil {
		return nil, errNoConnection
	}
	doms, err := conn.ListAllDomains(0)
	if err != nil {
		return nil, err
	}
	out := make([]vmClassifier, 0, len(doms))
	for i := range doms {
		n, _ := doms[i].GetName()
		u, _ := doms[i].GetUUIDString()
		if n != "" {
			out = append(out, vmClassifier{name: n, uuid: u})
		}
		doms[i].Free()
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i].name) > len(out[j].name) })
	return out, nil
}

// classifyVolume wraps volumeToModel and tags volumes that are
// internal qcow2 snapshots of a known VM. Naming convention used by
// the libvirt/qemu driver for internal snapshots: "<vmname>.<snap>"
// (no extension). Main disks use "<vmname>.qcow2" or "<vmname>.img".
// Attached disks use "<vmname>-<dev>.qcow2" (no dot before the
// extension, so they don't match the snapshot rule).
func (c *Connector) classifyVolume(vol *libvirt.StorageVol, poolName string, vms []vmClassifier) (models.StorageVolume, error) {
	v, err := volumeToModel(vol, poolName)
	if err != nil {
		return v, err
	}
	for _, vm := range vms {
		prefix := vm.name + "."
		if !strings.HasPrefix(v.Name, prefix) {
			continue
		}
		rest := strings.TrimPrefix(v.Name, prefix)
		// Main disk: "<vmname>.qcow2" / "<vmname>.img".
		// Attached disk: never matches this rule.
		// Snapshot: "<vmname>.<snap>" with non-empty rest that
		// doesn't end in a known disk extension.
		if rest == "" || rest == "qcow2" || rest == "img" {
			return v, nil
		}
		v.IsSnapshot = true
		v.SnapshotOfVMID = vm.uuid
		v.ParentVolume = vm.name + ".qcow2"
		return v, nil
	}
	return v, nil
}

// lookupSnapshotVolume finds a volume by name in the given pool and
// returns just the metadata needed to enrich a snapshot record
// (currently the libvirt "Allocation", which is the data size when
// the snapshot was created). Returns an error if the pool or volume
// is not found.
func (c *Connector) lookupSnapshotVolume(poolName, volName string) (models.StorageVolume, error) {
	return c.GetStorageVolume(poolName, volName)
}

func (c *Connector) CreateStorageVolume(req models.CreateVolumeRequest) (models.StorageVolume, error) {
	if err := c.ensureConnected(); err != nil {
		return models.StorageVolume{}, err
	}

	if !nameRE.MatchString(req.Name) {
		return models.StorageVolume{}, fmt.Errorf("invalid volume name %q (allowed: A-Z a-z 0-9 . _ -)", req.Name)
	}

	// Pool "purpose" (disk vs iso) is an informational label only — any
	// pool can hold both VM disks and ISOs, so volume creation is not
	// gated on it.
	pool, err := c.pool(req.Pool)
	if err != nil {
		return models.StorageVolume{}, fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()

	format := req.Format
	if format == "" {
		format = "qcow2"
	}
	// Whitelist the format: it is interpolated into XML and later into
	// qemu-img invocations, so anything outside qcow2/raw is rejected.
	switch format {
	case "qcow2", "raw":
	default:
		return models.StorageVolume{}, fmt.Errorf("unsupported volume format %q (allowed: qcow2, raw)", format)
	}

	xmlStr := fmt.Sprintf(`<volume>
  <name>%s</name>
  <capacity unit='G'>%d</capacity>
  <target>
    <format type='%s'/>
    <permissions>
      <mode>0644</mode>
    </permissions>
  </target>
</volume>`, req.Name, req.Capacity, format)

	// Use standard thin provisioning (flag 0) so the volume is created as a sparse
	// image without forcing preallocation=falloc.
	vol, err := pool.StorageVolCreateXML(xmlStr, 0)
	if err != nil {
		return models.StorageVolume{}, fmt.Errorf("create volume: %w", volumesFixed(err))
	}
	defer vol.Free()

	return volumeToModel(vol, req.Pool)
}

func (c *Connector) DeleteStorageVolume(poolName, volName string) error {
	if err := c.ensureConnected(); err != nil {
		return err
	}

	pool, err := c.pool(poolName)
	if err != nil {
		return fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()

	vol, err := c.lookupVolRefreshing(pool, volName)
	if err != nil {
		return notFoundAsVolume("lookup volume", err)
	}
	defer vol.Free()

	if c.isRemote() { // whoever deletes one here has already looked
		if err := c.notNeeded(vol); err != nil {
			return err
		}
	}
	return volumesFixed(vol.Delete(libvirt.STORAGE_VOL_DELETE_NORMAL))
}

// notNeeded returns an error if a VM has the volume or other disks are built on it.
func (c *Connector) notNeeded(vol *libvirt.StorageVol) error {
	path, err := vol.GetPath()
	if err != nil {
		return err
	}
	atts, err := c.PathAttachments(path)
	if err != nil {
		return err
	}
	if len(atts) > 0 {
		return fmt.Errorf("%w (%s)", ErrVolumeInUse, atts[0].VMName)
	}
	built, err := c.imagesOn(path)
	if err != nil {
		return err
	}
	for i := range built {
		built[i] = filepath.Base(built[i])
	}
	if len(built) > 0 {
		return fmt.Errorf("%w: %s", ErrVolumeHasDependents, strings.Join(built, ", "))
	}
	return nil
}

// volumesFixed explains the error of a pool that cannot make, remove or resize
// its volumes, such as an iSCSI one.
func volumesFixed(err error) error {
	if errors.Is(err, libvirt.ERR_NO_SUPPORT) {
		return ErrVolumesFixed
	}
	return err
}

// FindVolumeAttachments scans every domain's XML for disks or cdroms
// whose source resolves to the given volume's path. The storage delete
// guards use this so a volume still referenced by any VM — running or
// not — can never be removed.
func (c *Connector) FindVolumeAttachments(poolName, volName string) ([]models.VolumeAttachment, error) {
	vol, err := c.GetStorageVolume(poolName, volName)
	if err != nil {
		return nil, err
	}
	is := c.pathMatcher(vol.Path)
	return c.attachments(func(src diskSource) bool {
		return is(src) || src.Pool == poolName && src.Volume == volName
	})
}

// FindZVolAttachments scans every domain's XML for block disks referencing
// the given zvol name or /dev/zvol device path.
func (c *Connector) FindZVolAttachments(zvolName string) ([]models.VolumeAttachment, error) {
	device := "/dev/zvol/" + strings.TrimPrefix(strings.TrimSpace(zvolName), "/dev/zvol/")
	return c.attachments(func(src diskSource) bool { return src.Device == device })
}

// PoolAttachments returns the disks and cdroms that VMs have in a pool, whether
// or not its server answers.
func (c *Connector) PoolAttachments(name string) ([]models.VolumeAttachment, error) {
	ref, err := c.poolNamed(name)
	if err != nil {
		return nil, err
	}
	var here func(path string) bool
	switch extractPoolType(ref.xml) {
	case "iscsi":
		disk := "-iscsi-" + extractSourceDevice(ref.xml) + "-lun-"
		here = func(path string) bool { return strings.Contains(path, disk) }
	case "disk", "mpath", "scsi": // other pools have disks in the same folder
		vols, err := c.ListStorageVolumes(name)
		if err != nil {
			return nil, err
		}
		here = func(path string) bool {
			return slices.ContainsFunc(vols, func(v models.StorageVolume) bool { return v.Path == path })
		}
	default:
		sources := newDomainDiskSources(c.isRemote())
		dir, mounted := sources.pathKey(ref.path), ref.isShare()
		here = func(path string) bool {
			key := sources.pathKey(path)
			return filepath.Dir(key) == dir || mounted && within(dir, key) || filepath.Dir(path) == filepath.Clean(ref.path)
		}
	}
	return c.attachments(func(src diskSource) bool {
		return src.Pool == name || src.File != "" && here(src.File) || src.Device != "" && here(src.Device)
	})
}

// PathAttachments returns the disks and cdroms of VMs that are the file or the
// block device path.
func (c *Connector) PathAttachments(path string) ([]models.VolumeAttachment, error) {
	return c.attachments(c.pathMatcher(path))
}

func (c *Connector) pathMatcher(path string) func(diskSource) bool {
	sources := newDomainDiskSources(c.isRemote())
	key := sources.pathKey(path)
	return func(src diskSource) bool {
		file := cmp.Or(src.File, src.Device)
		if src.Pool != "" {
			ref, err := c.poolNamed(src.Pool)
			if err != nil {
				return false // the VM has a disk that does not exist
			}
			file = filepath.Join(ref.path, src.Volume)
		}
		return file != "" && sources.pathKey(file) == key
	}
}

// attachments returns the disks and cdroms that match, of what each VM has now
// and of what it will have at its next start. It only reads the definitions, so
// it works with any storage off. If one cannot be read it is an error: whoever
// asks is about to delete something.
func (c *Connector) attachments(match func(diskSource) bool) ([]models.VolumeAttachment, error) {
	if err := c.ensureConnected(); err != nil {
		return nil, err
	}
	doms, err := c.Get().ListAllDomains(0)
	if err != nil {
		return nil, fmt.Errorf("list domains: %w", err)
	}
	defer func() {
		for i := range doms {
			_ = doms[i].Free()
		}
	}()
	out := []models.VolumeAttachment{}
	for i := range doms {
		found, err := domainAttachments(&doms[i], match)
		if err != nil && !isNoDomainErr(err) { // deleted meanwhile
			return nil, fmt.Errorf("read the disks of a VM: %w", err)
		}
		out = append(out, found...)
	}
	return out, nil
}

func domainAttachments(dom *libvirt.Domain, match func(diskSource) bool) (out []models.VolumeAttachment, err error) {
	name, err := dom.GetName()
	if err != nil {
		return nil, err
	}
	uuid, err := dom.GetUUIDString()
	if err != nil {
		return nil, err
	}
	state, _, err := dom.GetState()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, flags := range []libvirt.DomainXMLFlags{0, libvirt.DOMAIN_XML_INACTIVE} {
		desc, err := dom.GetXMLDesc(flags)
		if err != nil {
			return nil, err
		}
		var def struct {
			Disks []struct {
				Device string     `xml:"device,attr"`
				Source diskSource `xml:"source"`
				Target struct {
					Dev string `xml:"dev,attr"`
				} `xml:"target"`
			} `xml:"devices>disk"`
		}
		if err := xml.Unmarshal([]byte(desc), &def); err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		for _, d := range def.Disks {
			if seen[d.Target.Dev] || !match(d.Source) {
				continue
			}
			seen[d.Target.Dev] = true
			out = append(out, models.VolumeAttachment{
				VMID: uuid, VMName: name, State: string(stateToVMState(state)), Device: d.Device, Target: d.Target.Dev,
			})
		}
	}
	return out, nil
}

// DeleteVMDiskFiles deletes only the file volumes authorized by the caller.
// Pools are searched for backing dependencies, never for additional targets.
func (c *Connector) DeleteVMDiskFiles(volumes []models.DiskVolumeRef) (deleted []string, skipped []string, err error) {
	if len(volumes) == 0 {
		return nil, nil, nil
	}
	if err := c.ensureConnected(); err != nil {
		return nil, nil, err
	}
	vms, err := c.snapshotClassifierVms()
	if err != nil {
		return nil, nil, err
	}
	seen := make(map[models.DiskVolumeRef]int, len(volumes))
	var pending []models.DiskVolumeRef
	for _, ref := range volumes {
		key := ref
		key.Snapshot = false
		if index, ok := seen[key]; ok {
			pending[index].Snapshot = pending[index].Snapshot || ref.Snapshot
			continue
		}
		seen[key] = len(pending)
		pending = append(pending, ref)
	}
	for len(pending) > 0 {
		var retry []models.DiskVolumeRef
		for _, ref := range pending {
			if err := c.deleteVMDiskVolume(ref, vms); err != nil {
				slog.Warn("vm_disk_kept", "pool", ref.Pool, "volume", ref.Name, "err", err)
				retry = append(retry, ref)
				continue
			}
			deleted = append(deleted, ref.Pool+"/"+ref.Name)
		}
		if len(retry) == len(pending) {
			for _, ref := range retry {
				skipped = append(skipped, ref.Source)
			}
			break
		}
		pending = retry
	}
	return deleted, skipped, nil
}

func (c *Connector) deleteVMDiskVolume(ref models.DiskVolumeRef, vms []vmClassifier) error {
	pool, err := c.pool(ref.Pool)
	if err != nil {
		return err
	}
	defer pool.Free()
	vol, err := c.lookupVolRefreshing(pool, ref.Name)
	if err != nil {
		return err
	}
	defer vol.Free()

	info, err := vol.GetInfo()
	if err != nil {
		return err
	}
	v, err := c.classifyVolume(vol, ref.Pool, vms)
	if err != nil {
		return err
	}
	if info.Type != libvirt.STORAGE_VOL_FILE || !vmDiskVolumeAllowed(v, ref) {
		return fmt.Errorf("volume %s/%s is not the expected VM disk", ref.Pool, ref.Name)
	}
	if err := c.notNeeded(vol); err != nil {
		return err
	}
	return vol.Delete(libvirt.STORAGE_VOL_DELETE_NORMAL)
}

func vmDiskVolumeAllowed(v models.StorageVolume, ref models.DiskVolumeRef) bool {
	return (!v.IsSnapshot || ref.Snapshot) && v.Path != "" && v.Path == ref.Source
}

func (c *Connector) GetISOs(poolName string) ([]models.ISOScanResult, error) {
	if err := c.ensureConnected(); err != nil {
		return nil, err
	}

	pool, err := c.pool(poolName)
	if err != nil {
		return nil, fmt.Errorf("lookup pool %s: %w", poolName, err)
	}
	defer pool.Free()

	// Refresh before listing: files written straight into the pool
	// directory (curl uploads, external copies) are invisible to
	// libvirt's cached volume registry until it rescans.
	_ = c.rescan(pool)

	poolPath := extractPoolPathFromPool(pool)
	vols, err := pool.ListAllStorageVolumes(0)
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}

	result := make([]models.ISOScanResult, 0)
	for i := range vols {
		name, _ := vols[i].GetName()
		if !isISOPoolFile(name) {
			vols[i].Free()
			continue
		}
		info, err := vols[i].GetInfo()
		if err != nil {
			vols[i].Free()
			continue
		}
		fullPath := name
		if poolPath != "" && !strings.HasPrefix(name, "/") {
			fullPath = poolPath + "/" + name
		}
		result = append(result, models.ISOScanResult{
			Path: fullPath,
			Name: name,
			Size: int64(info.Capacity),
			Pool: poolName,
		})
		vols[i].Free()
	}

	return result, nil
}

func (c *Connector) RefreshPool(name string) error {
	if err := c.ensureConnected(); err != nil {
		return err
	}
	pool, err := c.pool(name)
	if err != nil {
		return fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()
	return c.refresh(pool)
}

// GetPoolPath returns the folder of a pool for whoever is about to use its
// files, so it is an error if its server does not answer.
func (c *Connector) GetPoolPath(name string) (string, error) {
	if err := c.ensureConnected(); err != nil {
		return "", err
	}
	ref, err := c.poolNamed(name)
	if err != nil {
		return "", err
	}
	if ref.path == "" {
		return "", fmt.Errorf("pool %q has no filesystem path", name)
	}
	if isBlockDevice(ref.path) {
		// A file written there would be in the memory of the host.
		return "", fmt.Errorf("pool %s: %w", name, ErrVolumesFixed)
	}
	if err := c.shareMounted(ref); err != nil {
		return "", err
	}
	if _, err := c.folder(ref); err != nil {
		return "", err
	}
	return ref.path, nil
}

func extractPoolPathFromPool(pool *libvirt.StoragePool) string {
	xmlDesc, _ := pool.GetXMLDesc(0)
	return extractPoolPath(xmlDesc)
}

func (c *Connector) poolPurpose(name string) string {
	if c.purposes != nil {
		if p := c.purposes.Get(name); p != "" {
			return p
		}
	}
	return InferPoolPurpose(name)
}

func (c *Connector) storagePoolToModel(pool *libvirt.StoragePool) (models.StoragePool, error) {
	ref, err := readPool(pool)
	if err != nil {
		return models.StoragePool{}, err
	}
	return c.poolModel(ref), nil
}

// poolModel describes a pool to the user. One whose server is off is
// "unavailable", with the figures that libvirt had.
func (c *Connector) poolModel(ref poolRef) models.StoragePool {
	p := models.StoragePool{
		Name:         ref.name,
		Type:         extractPoolType(ref.xml),
		Path:         ref.path,
		Purpose:      c.poolPurpose(ref.name),
		Capacity:     safeUint64ToInt64(ref.info.Capacity),
		Allocated:    safeUint64ToInt64(ref.info.Allocation),
		Available:    safeUint64ToInt64(ref.info.Available),
		State:        "inactive",
		Autostart:    ref.autostart,
		SourceHost:   extractSourceHost(ref.xml),
		SourcePort:   extractSourcePort(ref.xml),
		SourceDevice: extractSourceDevice(ref.xml),
		SourceDir:    extractSourceDir(ref.xml),
		SourceFormat: extractPoolFormatFromXML(ref.xml),
	}
	if ref.active {
		p.State = "active"
	}
	device, err := c.folder(ref)
	if err != nil {
		p.State = PoolUnavailable
	}
	p.DeviceID = device
	// libvirt reports the filesystem's allocation for a dir pool, so every
	// dir pool on the same filesystem showed the same number (an empty ISO
	// pool read as ~15 GB). Sum the volumes for dir pools instead.
	if p.Type == "dir" && ref.active {
		if used, ok := c.poolUsage(p); ok {
			p.Allocated = used
		}
	}
	return p
}

// poolUsage adds up what the volumes of a pool take. While it cannot be known
// it is what it was the last time.
func (c *Connector) poolUsage(p models.StoragePool) (used int64, ok bool) {
	if p.State != PoolUnavailable {
		used, err := c.askUsage.Ask(p.Name, usageWait, func() (int64, error) {
			used, err := c.sumVolumes(p.Name)
			if err == nil {
				c.lastUsage.Store(p.Name, used)
			}
			return used, err
		})
		if err == nil {
			return used, true
		}
	}
	last, ok := c.lastUsage.Load(p.Name)
	if !ok {
		return 0, false
	}
	return last.(int64), true
}

func (c *Connector) sumVolumes(name string) (int64, error) {
	pool, err := c.pool(name)
	if err != nil {
		return 0, err
	}
	defer pool.Free()
	vols, err := pool.ListAllStorageVolumes(0)
	if err != nil {
		return 0, err
	}
	var sum uint64
	for i := range vols {
		if info, err := vols[i].GetInfo(); err == nil {
			sum += info.Allocation
		}
		_ = vols[i].Free()
	}
	return safeUint64ToInt64(sum), nil
}

func safeUint64ToInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

func volumeToModel(vol *libvirt.StorageVol, poolName string) (models.StorageVolume, error) {
	name, _ := vol.GetName()
	info, err := vol.GetInfo()
	if err != nil {
		return models.StorageVolume{}, err
	}

	xmlDesc, _ := vol.GetXMLDesc(0)
	format := extractVolumeFormat(xmlDesc)
	if info.Type == libvirt.STORAGE_VOL_BLOCK {
		format = "raw"
	}

	path, _ := vol.GetPath()

	return models.StorageVolume{
		Name:      name,
		Pool:      poolName,
		Path:      path,
		Format:    format,
		Capacity:  safeUint64ToInt64(info.Capacity),
		Allocated: safeUint64ToInt64(info.Allocation),
	}, nil
}

func extractPoolType(xml string) string {
	start := `<pool type='`
	s := strings.Index(xml, start)
	if s < 0 {
		start = `<pool type="`
		s = strings.Index(xml, start)
		if s < 0 {
			return "dir"
		}
	}
	s += len(start)
	e := strings.Index(xml[s:], "'")
	if e < 0 {
		e = strings.Index(xml[s:], "\"")
		if e < 0 {
			return "dir"
		}
	}
	return xml[s : s+e]
}

func extractPoolPath(xml string) string {
	start := `<path>`
	s := strings.Index(xml, start)
	if s < 0 {
		return ""
	}
	s += len(start)
	e := strings.Index(xml[s:], "</path>")
	if e < 0 {
		return ""
	}
	return xml[s : s+e]
}

func (c *Connector) ResizeStorageVolume(poolName, volName string, newSizeGB int64) error {
	if err := c.ensureConnected(); err != nil {
		return err
	}

	pool, err := c.pool(poolName)
	if err != nil {
		return fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()
	vol, err := c.lookupVolRefreshing(pool, volName)
	if err != nil {
		return notFoundAsVolume("lookup volume", err)
	}
	defer vol.Free()
	return volumesFixed(vol.Resize(uint64(newSizeGB)*1024*1024*1024, libvirt.StorageVolResizeFlags(0)))
}

// DeletePool removes a pool from libvirt. Its folder and the files in it stay:
// creating it again with the same path picks them up. The server of the pool may
// be gone for good.
func (c *Connector) DeletePool(name string) error {
	if err := c.ensureConnected(); err != nil {
		return err
	}
	ref, err := c.poolNamed(name)
	if err != nil {
		return err
	}
	_, down := c.folder(ref)
	if down == nil && ref.active && ref.isShare() {
		// For some seconds the kernel still knows what is in the folder.
		ctx, cancel := context.WithTimeout(context.Background(), poolWait)
		if err := shareServerAnswers(ctx, ref); errors.Is(err, ErrPoolDown) {
			down = err
		}
		cancel()
	}
	// To unmount a share libvirt looks at all those of the host, and it waits if
	// the server of any of them is off. It ends by itself when that one fails.
	_, err = c.removing.Ask(name, removePoolWait, func() (struct{}, error) {
		c.deleting.Store(name, nil)
		defer c.poolsChanged()
		defer c.deleting.Delete(name)
		err := c.removePool(ref, down != nil && ref.isShare())
		if err != nil {
			slog.Warn("pool_delete_failed", "pool", name, "err", err)
		}
		return struct{}{}, err
	})
	if errors.Is(err, safego.ErrNoAnswer) {
		return poolDown(ref.where(), errPoolStopping)
	}
	return err
}

// removePool makes libvirt and WebKVM forget a pool. detach unmounts its share
// first, because libvirt would wait for the server to do it.
func (c *Connector) removePool(ref poolRef, detach bool) error {
	name := ref.name
	if detach {
		if err := hostMounts.Detach(filepath.Clean(ref.path)); err != nil {
			return err
		}
	}
	pool, err := c.storage().LookupStoragePoolByName(name)
	if err != nil {
		return fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()
	if info, err := pool.GetInfo(); err == nil && info.State == libvirt.STORAGE_POOL_RUNNING {
		if err := pool.Destroy(); err != nil {
			slog.Warn("pool_stop_failed", "pool", name, "err", err)
		}
	}
	if err := pool.Undefine(); err != nil {
		return err
	}

	// Drop the purpose metadata for this pool so pool-purposes.json
	// doesn't accumulate stale entries.
	if c.purposes != nil {
		if err := c.purposes.Delete(name); err != nil {
			slog.Warn("pool_purpose_drop_failed", "pool", name, "err", err)
		}
	}

	// If this pool's directory is actually a self-managed SMB mount
	// (see smb_mount.go — libvirt's netfs driver can't carry CIFS
	// credentials, so an authenticated SMB pool is a plain "dir" pool
	// over our own systemd .mount unit), tear that mount down too.
	if !c.isRemote() && filepath.IsAbs(ref.path) && isSelfManagedSMBMount(ref.path) {
		if err := unmountSMBShare(name, ref.path); err != nil {
			slog.Warn("smb_unmount_failed", "pool", name, "err", err)
		}
	}

	// Clean up the libvirt secret and the on-disk mapping if this
	// pool had CIFS or iSCSI CHAP auth.
	// unsetCIFSSecret and unsetCHAPSecret are idempotent; safe to call even when no secret
	// exists for the pool.
	_ = unsetCIFSSecret(context.Background(), c, name)
	_ = unsetCHAPSecret(context.Background(), c, name)
	return nil
}

func (c *Connector) DeleteISO(name, poolName string) error {
	if err := c.ensureConnected(); err != nil {
		return err
	}

	pool, err := c.pool(poolName)
	if err != nil {
		return fmt.Errorf("lookup pool %s: %w", poolName, err)
	}
	defer pool.Free()

	vol, err := c.lookupVolRefreshing(pool, name)
	if err != nil {
		return notFoundAsVolume("lookup ISO", err)
	}
	defer vol.Free()

	return vol.Delete(libvirt.STORAGE_VOL_DELETE_NORMAL)
}

// isISOPoolFile reports whether name has an extension accepted in an
// ISO-purpose pool. Raw .img files are also boot media some distros
// ship instead of .iso (e.g. some cloud/netinstall images), so they're
// listed and manageable here the same way .iso files are.
func isISOPoolFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".iso") || strings.HasSuffix(lower, ".img")
}

// RenameISO renames an ISO/img file in a pool. The name must end with
// .iso or .img. The new name must not exist in the pool.
func (c *Connector) RenameISO(oldName, newName, poolName string) error {
	if err := c.ensureConnected(); err != nil {
		return err
	}

	if newName == "" || newName == oldName {
		return fmt.Errorf("invalid new name")
	}
	if !isISOPoolFile(newName) {
		return fmt.Errorf("new name must end with .iso or .img")
	}
	if strings.ContainsAny(newName, "/\\\x00") {
		return fmt.Errorf("new name contains invalid characters")
	}

	pool, err := c.pool(poolName)
	if err != nil {
		return fmt.Errorf("lookup pool %s: %w", poolName, err)
	}
	defer pool.Free()

	// Refuse if a volume with the new name already exists.
	if vol, err := c.lookupVolRefreshing(pool, newName); err == nil {
		vol.Free()
		return fmt.Errorf("an ISO named %q already exists in pool %q", newName, poolName)
	}

	vol, err := c.lookupVolRefreshing(pool, oldName)
	if err != nil {
		return notFoundAsVolume(fmt.Sprintf("lookup ISO %q", oldName), err)
	}
	defer vol.Free()

	oldPath, err := vol.GetPath()
	if err != nil || oldPath == "" {
		return fmt.Errorf("get ISO path: %w", err)
	}
	newPath := filepath.Join(filepath.Dir(oldPath), newName)

	if err := os.Rename(oldPath, newPath); err != nil {
		return fmt.Errorf("rename file: %w", err)
	}

	if err := c.refresh(pool); err != nil {
		// Try to roll back
		_ = os.Rename(newPath, oldPath)
		return fmt.Errorf("refresh pool: %w", err)
	}
	return nil
}

func extractVolumeFormat(xml string) string {
	start := `<format type='`
	s := strings.Index(xml, start)
	if s < 0 {
		start = `<format type="`
		s = strings.Index(xml, start)
		if s < 0 {
			return "raw"
		}
	}
	s += len(start)
	e := strings.Index(xml[s:], "'")
	if e < 0 {
		e = strings.Index(xml[s:], "\"")
		if e < 0 {
			return "raw"
		}
	}
	return xml[s : s+e]
}

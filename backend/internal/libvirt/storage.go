package libvirt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"webkvm/internal/config"
	"webkvm/internal/fsutil"
	"webkvm/internal/models"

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

	pools, err := c.conn.ListAllStoragePools(libvirt.CONNECT_LIST_STORAGE_POOLS_ACTIVE | libvirt.CONNECT_LIST_STORAGE_POOLS_INACTIVE)
	if err != nil {
		return nil, fmt.Errorf("list pools: %w", err)
	}

	result := make([]models.StoragePool, 0, len(pools))
	for i := range pools {
		p, err := c.storagePoolToModel(&pools[i])
		pools[i].Free()
		if err != nil {
			continue
		}
		result = append(result, p)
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
	if selfManagedSMB {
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

	pool, err := c.conn.StoragePoolDefineXML(xmlStr, 0)
	if err != nil {
		if selfManagedSMB {
			_ = unmountSMBShare(req.Name, req.Path)
		}
		if hasCHAPAuth {
			_ = unsetCHAPSecret(ctx, c, req.Name)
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

	// Custom pools must survive a libvirtd restart, or every ISO/disk in
	// them becomes unreachable after the first reboot. Stored pools only;
	// netfs mounts handled by libvirt follow the same rule.
	if poolType == "dir" || poolType == "netfs" {
		if err := pool.SetAutostart(true); err != nil {
			slog.Warn("pool_autostart_failed", "pool", req.Name, "err", err)
		}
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
	p, err := c.conn.LookupStoragePoolByName(name)
	if err != nil {
		return fmt.Errorf("lookup pool: %w", err)
	}
	p.Free()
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

	// Look up the existing pool to make sure it's a CIFS or iSCSI pool before
	// we touch libvirt secrets.
	pool, err := c.conn.LookupStoragePoolByName(name)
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
	if p, err := c.conn.LookupStoragePoolByName(name); err == nil {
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

	var secretUUID string
	if pType == "iscsi" {
		targetIQN := extractSourceDevice(xmlDesc)
		ref, err := defineCHAPSecret(ctx, c, name, targetIQN, user, pass)
		if err != nil {
			return models.StoragePool{}, fmt.Errorf("iscsi chap secret rotation: %w", err)
		}
		secretUUID = ref.SecretUUID
	} else {
		ref, err := defineCIFSSecret(ctx, c, name, "cifs-"+name, user, pass)
		if err != nil {
			return models.StoragePool{}, fmt.Errorf("cifs secret rotation: %w", err)
		}
		secretUUID = ref.SecretUUID
	}

	p, err := c.conn.LookupStoragePoolByName(name)
	if err != nil {
		return models.StoragePool{}, fmt.Errorf("lookup pool for redefine: %w", err)
	}
	poolXML, _ := p.GetXMLDesc(0)
	p.Free()
	autostart := extractAutostartFromXML(poolXML)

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
	if _, err := c.conn.StoragePoolDefineXML(newXML, 0); err != nil {
		return models.StoragePool{}, fmt.Errorf("redefine pool with new secret: %w", err)
	}
	// Re-apply autostart (DefineXML on an existing pool keeps the
	// autostart flag, but be defensive).
	if p2, err := c.conn.LookupStoragePoolByName(name); err == nil {
		_ = p2.SetAutostart(autostart)
		p2.Free()
	}

	if p3, err := c.conn.LookupStoragePoolByName(name); err == nil {
		defer p3.Free()
		return c.storagePoolToModel(p3)
	}
	return c.storagePoolToModelByName(name)
}

// storagePoolToModelByName is a fallback for when storagePoolToModel
// already had its pool freed (used after a redefine).
func (c *Connector) storagePoolToModelByName(name string) (models.StoragePool, error) {
	p, err := c.conn.LookupStoragePoolByName(name)
	if err != nil {
		return models.StoragePool{}, err
	}
	defer p.Free()
	return c.storagePoolToModel(p)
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
	if rerr := pool.Refresh(0); rerr == nil {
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
	c.mu.RLock()
	connected := c.conn != nil
	c.mu.RUnlock()
	if connected {
		if pools, err := c.ListStoragePools(); err == nil {
			for _, p := range pools {
				if p.Path != "" && allowed(p.Name) && poolPurposeAllowsMedia(p.Purpose) {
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
	pools, err := c.ListStoragePools()
	if err != nil && c.conn != nil {
		pools = nil
	}
	if scope.AllowedPools != nil {
		allowed := pools[:0:0]
		for _, p := range pools {
			if scope.AllowedPools[p.Name] {
				allowed = append(allowed, p)
			}
		}
		pools = allowed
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
	return "", fmt.Errorf("media file %q not found in any storage pool", media)
}

func (c *Connector) GetStorageVolume(poolName, volName string) (models.StorageVolume, error) {
	if err := c.ensureConnected(); err != nil {
		return models.StorageVolume{}, err
	}

	pool, err := c.conn.LookupStoragePoolByName(poolName)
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
// poolName. Same semantics as GetStorageVolume without building the
// model (and without formatting errors): a failed lookup means absent.
// Used by the appliance deploy pre-flight so a deployment whose target
// filename is already taken is rejected BEFORE os.Rename can overwrite
// the existing volume's backing file.
func (c *Connector) VolumeExists(poolName, volName string) (bool, error) {
	if err := c.ensureConnected(); err != nil {
		return false, err
	}
	if poolName == "" || volName == "" {
		return false, fmt.Errorf("empty pool or volume name")
	}
	pool, err := c.conn.LookupStoragePoolByName(poolName)
	if err != nil {
		return false, fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()

	if vol, err := c.lookupVolRefreshing(pool, volName); err == nil {
		vol.Free()
		return true, nil
	}
	return false, nil
}

func (c *Connector) ListStorageVolumes(poolName string) ([]models.StorageVolume, error) {
	if err := c.ensureConnected(); err != nil {
		return nil, err
	}

	pool, err := c.conn.LookupStoragePoolByName(poolName)
	if err != nil {
		return nil, fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()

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
		// A dir-purpose pool nested inside another pool's own directory
		// (e.g. an ISO pool whose path lives under a disk pool's path)
		// shows up here as a directory-typed "volume" — never a real
		// disk file, so it can't be resized/deleted/attached as one.
		// Skip anything that isn't a plain file before it ever reaches
		// the UI's volume pickers.
		if info, ierr := vols[i].GetInfo(); ierr == nil && info.Type != libvirt.STORAGE_VOL_FILE {
			vols[i].Free()
			continue
		}
		v, err := c.classifyVolume(&vols[i], poolName, vms)
		vols[i].Free()
		if err != nil {
			continue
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
	doms, err := c.conn.ListAllDomains(0)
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
	pool, err := c.conn.LookupStoragePoolByName(req.Pool)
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
		return models.StorageVolume{}, fmt.Errorf("create volume: %w", err)
	}
	defer vol.Free()

	return volumeToModel(vol, req.Pool)
}

func (c *Connector) DeleteStorageVolume(poolName, volName string) error {
	if err := c.ensureConnected(); err != nil {
		return err
	}

	pool, err := c.conn.LookupStoragePoolByName(poolName)
	if err != nil {
		return fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()

	vol, err := c.lookupVolRefreshing(pool, volName)
	if err != nil {
		return notFoundAsVolume("lookup volume", err)
	}
	defer vol.Free()

	return vol.Delete(libvirt.STORAGE_VOL_DELETE_NORMAL)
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
	return c.findPathAttachments(vol.Path)
}

// FindZVolAttachments scans every domain's XML for block disks referencing
// the given zvol name or /dev/zvol device path.
func (c *Connector) FindZVolAttachments(zvolName string) ([]models.VolumeAttachment, error) {
	doms, err := c.ListDomains()
	if err != nil {
		return nil, err
	}
	cleanZVol := strings.TrimPrefix(strings.TrimSpace(zvolName), "/dev/zvol/")
	devPath := "/dev/zvol/" + cleanZVol
	out := []models.VolumeAttachment{}
	for _, vm := range doms {
		xmlDesc, err := c.GetDomainXML(vm.ID)
		if err != nil {
			continue // unreachable domain: skip, never fail the scan
		}
		for _, d := range c.parseDisks(xmlDesc) {
			if d.BlockDev == devPath || d.ZVol == cleanZVol || (d.BlockDev != "" && strings.TrimPrefix(d.BlockDev, "/dev/zvol/") == cleanZVol) {
				out = append(out, models.VolumeAttachment{
					VMID:   vm.ID,
					VMName: vm.Name,
					State:  string(vm.State),
					Device: d.Device,
					Target: d.Target,
				})
			}
		}
	}
	return out, nil
}

func (c *Connector) findPathAttachments(path string) ([]models.VolumeAttachment, error) {
	doms, err := c.ListDomains()
	if err != nil {
		return nil, err
	}
	sources := newDomainDiskSources(c.isRemote())
	pathKey := sources.pathKey(path)
	out := []models.VolumeAttachment{}
	for _, vm := range doms {
		xmlDesc, err := c.GetDomainXML(vm.ID)
		if err != nil {
			continue // unreachable domain: skip, never fail the scan
		}
		for _, d := range c.parseDisks(xmlDesc) {
			if d.Source == "" || sources.pathKey(d.Source) != pathKey {
				continue
			}
			out = append(out, models.VolumeAttachment{
				VMID:   vm.ID,
				VMName: vm.Name,
				State:  string(vm.State),
				Device: d.Device,
				Target: d.Target,
			})
		}
	}
	return out, nil
}

// isBaseImageCacheName reports whether a volume name is a cached base
// cloud image (api.baseImageName: "base-<id>.qcow2"). Those share disk
// pools with ordinary VM disks, and the name sweep below must never
// treat one as a VM's disk.
func isBaseImageCacheName(name string) bool {
	return strings.HasPrefix(name, "base-") && strings.HasSuffix(name, ".qcow2")
}

// vmDiskSweepMatcher builds the predicate DeleteVMDiskFiles uses to pick
// the volumes belonging to vmName.
//
// exact holds the VM's actual disk filenames (from its domain XML),
// which matter after a rename: the name-based convention (<vm>.qcow2)
// no longer matches once the domain is renamed. A volume is a match
// if it is one of the exact names OR follows the name convention.
//
// The convention match is a guess, so it never claims a cached base
// image: a VM named "base-rocky" would otherwise match
// base-rocky-9.qcow2 via <vm>-<N>.qcow2 and delete the shared cache.
// A base-image-shaped name is only deleted when the domain XML named
// it explicitly.
func vmDiskSweepMatcher(vmName string, exact []string) func(string) bool {
	exactSet := make(map[string]bool, len(exact))
	for _, e := range exact {
		exactSet[e] = true
	}
	if vmName == "" {
		return func(name string) bool { return exactSet[name] }
	}
	mainRe := regexp.MustCompile(fmt.Sprintf(`^%s(?:-\d+)?\.(?:qcow2|img)$`, regexp.QuoteMeta(vmName)))
	devRe := regexp.MustCompile(fmt.Sprintf(`^%s-[a-z]{2,4}\d*\.qcow2$`, regexp.QuoteMeta(vmName)))
	return func(name string) bool {
		if exactSet[name] {
			return true
		}
		if isBaseImageCacheName(name) {
			return false
		}
		return mainRe.MatchString(name) || devRe.MatchString(name)
	}
}

// DeleteVMDiskFiles removes storage volumes that follow the WebKVM disk
// naming convention for the given VM across ALL active pools:
//
//	<vm>.qcow2 | <vm>.img | <vm>-<N>.qcow2      (main / re-imports)
//	<vm>-<dev>.qcow2                             (attached disks)
//
// A candidate is deleted only when no other domain references its path;
// anything still attached (or snapshot views) is skipped and reported.
// Used by the optional "delete disks" flag on VM deletion.
func (c *Connector) DeleteVMDiskFiles(vmName string, exact ...string) (deleted []string, skipped []string, err error) {
	if vmName == "" && len(exact) == 0 {
		return nil, nil, nil
	}
	matches := vmDiskSweepMatcher(vmName, exact)

	pools, err := c.ListStoragePools()
	if err != nil {
		return nil, nil, err
	}
	// Resolved once: the dependency search covers every pool, and this
	// loop can consider many volumes.
	poolDirs := c.allPoolDirs()
	for _, p := range pools {
		vols, verr := c.ListStorageVolumes(p.Name)
		if verr != nil {
			continue
		}
		for _, v := range vols {
			if v.IsSnapshot || v.Name == vmName {
				continue
			}
			if !matches(v.Name) {
				continue
			}
			atts, aerr := c.FindVolumeAttachments(p.Name, v.Name)
			if aerr != nil || len(atts) > 0 {
				skipped = append(skipped, v.Name)
				continue
			}
			// The attachment check above cannot protect this one: the
			// caller undefines the domain before sweeping its disks,
			// so by now nothing is attached to anything. A template's
			// disk is the backing file of every linked clone made from
			// it, and deleting it destroys them all at once — with the
			// domain already gone, there is nothing left to undo.
			if v.Path != "" {
				deps, derr := backingDependents(v.Path, poolDirs)
				if derr != nil || len(deps) > 0 {
					skipped = append(skipped, v.Name)
					continue
				}
			}
			if derr := c.DeleteStorageVolume(p.Name, v.Name); derr != nil {
				skipped = append(skipped, v.Name)
				continue
			}
			deleted = append(deleted, v.Pool+"/"+v.Name)
		}
	}
	return deleted, skipped, nil
}

func (c *Connector) GetISOs(poolName string) ([]models.ISOScanResult, error) {
	if err := c.ensureConnected(); err != nil {
		return nil, err
	}

	pool, err := c.conn.LookupStoragePoolByName(poolName)
	if err != nil {
		return nil, fmt.Errorf("lookup pool %s: %w", poolName, err)
	}
	defer pool.Free()

	// Refresh before listing: files written straight into the pool
	// directory (curl uploads, external copies) are invisible to
	// libvirt's cached volume registry until it rescans.
	_ = pool.Refresh(0)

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
	pool, err := c.conn.LookupStoragePoolByName(name)
	if err != nil {
		return fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()
	return pool.Refresh(0)
}

func (c *Connector) GetPoolPath(name string) (string, error) {
	if err := c.ensureConnected(); err != nil {
		return "", err
	}
	pool, err := c.conn.LookupStoragePoolByName(name)
	if err != nil {
		return "", fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()
	xmlDesc, err := pool.GetXMLDesc(0)
	if err != nil {
		return "", fmt.Errorf("get pool XML: %w", err)
	}
	poolPath := extractPoolPath(xmlDesc)
	if poolPath == "" {
		return "", fmt.Errorf("pool %q has no filesystem path", name)
	}
	return poolPath, nil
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
	name, _ := pool.GetName()

	xmlDesc, _ := pool.GetXMLDesc(0)
	pType := extractPoolType(xmlDesc)
	pPath := extractPoolPath(xmlDesc)

	info, err := pool.GetInfo()
	if err != nil {
		return models.StoragePool{}, err
	}

	autostart, _ := pool.GetAutostart()

	state := "inactive"
	if info.State == libvirt.STORAGE_POOL_RUNNING {
		state = "active"
	}

	// libvirt reports the filesystem's allocation for a dir pool, so every
	// dir pool on the same filesystem showed the same number (an empty ISO
	// pool read as ~15 GB). Sum the volumes for dir pools instead.
	allocated := safeUint64ToInt64(info.Allocation)
	if pType == "dir" {
		if vols, verr := pool.ListAllStorageVolumes(0); verr == nil {
			var sum uint64
			for _, v := range vols {
				if vi, ierr := v.GetInfo(); ierr == nil {
					sum += vi.Allocation
				}
			}
			allocated = safeUint64ToInt64(sum)
		}
	}

	return models.StoragePool{
		Name:         name,
		Type:         pType,
		Path:         pPath,
		Purpose:      c.poolPurpose(name),
		Capacity:     safeUint64ToInt64(info.Capacity),
		Allocated:    allocated,
		Available:    safeUint64ToInt64(info.Available),
		State:        state,
		Autostart:    autostart,
		SourceHost:   extractSourceHost(xmlDesc),
		SourcePort:   extractSourcePort(xmlDesc),
		SourceDevice: extractSourceDevice(xmlDesc),
		SourceDir:    extractSourceDir(xmlDesc),
		SourceFormat: extractPoolFormatFromXML(xmlDesc),
		DeviceID:     deviceIDOf(pPath),
	}, nil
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

	pool, err := c.conn.LookupStoragePoolByName(poolName)
	if err != nil {
		return fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()
	vol, err := c.lookupVolRefreshing(pool, volName)
	if err != nil {
		return notFoundAsVolume("lookup volume", err)
	}
	defer vol.Free()
	return vol.Resize(uint64(newSizeGB)*1024*1024*1024, libvirt.StorageVolResizeFlags(0))
}

func (c *Connector) DeletePool(name string) error {
	if err := c.ensureConnected(); err != nil {
		return err
	}
	pool, err := c.conn.LookupStoragePoolByName(name)
	if err != nil {
		return fmt.Errorf("lookup pool: %w", err)
	}
	defer pool.Free()

	// Captured before Destroy/Undefine — the pool's own live state may
	// not be queryable afterward.
	xmlDesc, _ := pool.GetXMLDesc(0)
	poolPath := extractPoolPath(xmlDesc)

	info, err := pool.GetInfo()
	if err == nil && info.State == libvirt.STORAGE_POOL_RUNNING {
		pool.Destroy()
	}

	if err := pool.Undefine(); err != nil {
		return err
	}

	// Drop the purpose metadata for this pool so pool-purposes.json
	// doesn't accumulate stale entries. The actual directory and any
	// ISO/volume files inside it are intentionally left in place —
	// re-creating the pool with the same path picks them up
	// automatically.
	if c.purposes != nil {
		if err := c.purposes.Delete(name); err != nil {
			slog.Warn("pool_purpose_drop_failed", "pool", name, "err", err)
		}
	}

	// If this pool's directory is actually a self-managed SMB mount
	// (see smb_mount.go — libvirt's netfs driver can't carry CIFS
	// credentials, so an authenticated SMB pool is a plain "dir" pool
	// over our own systemd .mount unit), tear that mount down too.
	if poolPath != "" && isSelfManagedSMBMount(poolPath) {
		if err := unmountSMBShare(name, poolPath); err != nil {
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

	pool, err := c.conn.LookupStoragePoolByName(poolName)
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

	pool, err := c.conn.LookupStoragePoolByName(poolName)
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

	if err := pool.Refresh(0); err != nil {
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

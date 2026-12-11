package libvirt

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"webkvm/internal/fsutil"
	"webkvm/internal/models"
)

// ValidPoolName reports whether name is an acceptable storage pool name
// (letters, digits, '_', '-', '.'; no traversal). Exported for the API layer,
// which validates names a caller sends for a remote node before connecting.
func ValidPoolName(name string) bool { return validPoolName(name) }

// IsMediaVolumeName reports whether a volume name is boot media WebKVM lists
// as an ISO (.iso / .img), the same rule GetISOs applies.
func IsMediaVolumeName(name string) bool { return isISOPoolFile(name) }

// validRemoteVolumePath is the syntactic gate for a media path that must name
// a storage volume on a REMOTE node: absolute, already clean, no traversal,
// no control characters or quotes. Existence is checked through libvirt.
func validRemoteVolumePath(p string) bool {
	if p == "" || !strings.HasPrefix(p, "/") || path.Clean(p) != p {
		return false
	}
	if strings.Contains(p, "..") || strings.ContainsAny(p, "\x00\n\r\t'\"\\<>&") {
		return false
	}
	return true
}

var ErrCreateMediaForbidden = errors.New("VM installation media must be a shared image in an allowed ISO pool")

// authorizeCreateMedia checks the canonical file used in domain XML. A
// matching suffix or an allowed disk pool does not make a volume shared.
func authorizeCreateMedia(real string, pools []models.StoragePool, scope models.MediaScope) error {
	if strings.EqualFold(filepath.Ext(real), ".img") {
		return fmt.Errorf("%w: use an existing disk for writable images", ErrCreateMediaForbidden)
	}
	if !strings.EqualFold(filepath.Ext(real), ".iso") {
		return ErrCreateMediaForbidden
	}
	shared := false
	for _, pool := range pools {
		if !fsutil.InRoots(real, []string{pool.Path}) {
			continue
		}
		// Reject overlapping roots if any of them classifies this file
		// as private or is outside the caller's pool ACL.
		if pool.Purpose != PoolPurposeISO || (scope.AllowedPools != nil && !scope.AllowedPools[pool.Name]) {
			return ErrCreateMediaForbidden
		}
		shared = true
	}
	if !shared {
		return ErrCreateMediaForbidden
	}
	return nil
}

// resolveCreateMedia resolves an ISO / virtio ISO reference for CreateDomain.
// Local connectors resolve canonical paths and enforce shared media access for
// non-admins. A remote connector must never look at this host's filesystem:
// the reference has to
// be the path of a storage volume the node's libvirt knows (the API layer
// resolved it from the node's pools by name), confirmed here through
// LookupStorageVolByPath on that connection.
func (c *Connector) resolveCreateMedia(media string, scope models.MediaScope) (string, error) {
	if !c.isRemote() {
		real, err := c.resolveMediaPath(media, scope)
		if err != nil || scope.Admin || real == "" {
			return real, err
		}
		pools, err := c.ListStoragePools()
		if err != nil {
			return "", fmt.Errorf("verify installation media pools: %w", err)
		}
		if err := authorizeCreateMedia(real, pools, scope); err != nil {
			return "", err
		}
		return real, nil
	}
	if !validRemoteVolumePath(media) {
		return "", fmt.Errorf("media file %q rejected: a remote node only accepts volumes of its storage pools", media)
	}
	conn := c.Get()
	if conn == nil {
		return "", fmt.Errorf("media file %q: node not connected", media)
	}
	vol, err := conn.LookupStorageVolByPath(media)
	if err != nil {
		return "", fmt.Errorf("media file %q not found in any storage pool of the node", media)
	}
	defer vol.Free()
	p, err := vol.GetPath()
	if err != nil || p == "" {
		return "", fmt.Errorf("media file %q: cannot read the volume path", media)
	}
	return p, nil
}

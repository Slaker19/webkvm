package api

import (
	"errors"
	"fmt"
	"net/http"

	"webkvm/internal/audit"
	"webkvm/internal/compute"
	"webkvm/internal/models"

	"github.com/go-chi/chi/v5"
)

// requireVMAccess returns an error unless the caller is an admin or the
// recorded owner of vmID. A VM with no recorded owner is treated as
// admin-only for these operations: leaving it open to any operator would
// (and previously did) let every operator act on, console into, or export
// any unowned VM with no quota/ACL accounting at all.
//
// V13-D-01 (tags as policy): an owner may ALSO access a VM whose tags
// intersect their AllowedTags (e.g. a user granted tag "prod" may act on
// every VM carrying that tag). Admins are always exempt.
func (h *Handler) requireVMAccess(r *http.Request, vmID string) error {
	_, err := h.requireVMAccessOn(r, h.compute, vmID)
	return err
}

func (h *Handler) requireVMAccessOn(r *http.Request, backend compute.Backend, vmID string) (models.VMMeta, error) {
	username, role, _ := audit.FromRequest(r)
	if role == models.RoleAdmin {
		return models.VMMeta{}, nil
	}
	if backend != nil {
		meta, err := backend.GetVMMeta(vmID)
		if err == nil {
			owner := meta.OwnerID
			if owner == "" {
				owner = h.ownerOf(vmID)
			}
			if owner != "" && owner == username {
				return meta, nil
			}
			if vmHasAnyGroupFromSlice(meta.Groups, h.userAllowedGroups(username)) ||
				vmHasAnyTagFromSlice(meta.Tags, h.userAllowedTags(username)) {
				return meta, nil
			}
		}
	}
	return models.VMMeta{}, errors.New("forbidden: you do not have permission to access this VM")
}

// requireVolumeAccess reports whether the caller may mutate this storage
// volume, and returns the lookup error if one happened. Access is granted
// when the registered owner is the caller or one of the caller's effective
// groups matches the volume's groups. Admins are exempt.
//
// A volume with no registration (created outside WebKVM, or before the
// ownership migration finished) falls back to the evidence the backend
// already has: it must be attached to a VM the caller may access. That is
// the pre-ownership rule, and it is safe because it refuses detached
// volumes while the registry catches up.
//
// ok=false with a nil error is a denial, not a failure: a registered
// volume owned by somebody else is denied outright instead of falling
// through, and treating "no evidence" as permission is what let any
// operator resize or move another user's disk (WK-02 containment).
func (h *Handler) requireVolumeAccess(r *http.Request, pool, name string) (bool, error) {
	username, role, _ := audit.FromRequest(r)
	if role == models.RoleAdmin {
		return true, nil
	}
	if h.userStore == nil {
		return false, nil
	}
	u, err := h.userStore.Get(username)
	if err != nil || !u.Active {
		return false, nil
	}
	// Teams decide membership: reading u.AllowedGroups directly kept
	// granting access to a group an administrator had already removed.
	if h.volumeOwners != nil {
		if o, ok := h.volumeOwners.Get(pool, name); ok {
			if o.Owner != "" && o.Owner == username {
				return true, nil
			}
			allowed := h.effectiveGroups(u)
			for _, g := range o.Groups {
				if allowed[g] {
					return true, nil
				}
			}
			return false, nil
		}
	}
	if h.compute == nil {
		return false, nil
	}
	atts, err := h.compute.FindVolumeAttachments(pool, name)
	if err != nil {
		return false, err
	}
	if len(atts) == 0 {
		return false, nil
	}
	for _, att := range atts {
		if err := h.requireVMAccess(r, att.VMID); err != nil {
			return false, nil
		}
	}
	return true, nil
}

// requirePermission checks whether the calling user holds the requested capability.
// Admins are always authorized.
func (h *Handler) requirePermission(r *http.Request, perm string) error {
	username, role, _ := audit.FromRequest(r)
	if role == models.RoleAdmin {
		return nil
	}
	if h.userStore == nil {
		// Fail CLOSED: an un-wired user store must never silently grant a
		// named permission to a non-admin. Without the store we cannot
		// verify the capability, so deny.
		return errors.New("forbidden: authorization unavailable")
	}
	u, err := h.userStore.Get(username)
	if err != nil {
		return errors.New("forbidden: user not found")
	}
	if !u.HasPermission(perm) {
		return fmt.Errorf("forbidden: user lacks '%s' permission", perm)
	}
	return nil
}

// requireCapability is chi middleware enforcing a named capability for
// every route nested under it. Access to a VM and the right to perform a
// given action on it are two separate questions: requireVMOwnership
// answers "may you touch this VM at all", this answers "may you do this
// kind of thing anywhere". Both must pass.
func (h *Handler) requireCapability(perm string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := h.requirePermission(r, perm); err != nil {
				jsonErr(w, http.StatusForbidden, err.Error())
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// requireVMOwnership is chi middleware that enforces requireVMAccess for
// every request nested under a route with a {id} URL param naming a VM.
func (h *Handler) requireVMOwnership(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		if err := h.requireVMAccess(r, id); err != nil {
			jsonErr(w, http.StatusForbidden, err.Error())
			return
		}
		next.ServeHTTP(w, r)
	})
}

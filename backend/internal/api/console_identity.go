package api

import (
	"context"
	"net/http"
	"strings"

	"webkvm/internal/audit"
	"webkvm/internal/compute"
	"webkvm/internal/models"

	"github.com/go-chi/chi/v5"
)

type consoleVMKey struct{}

type consoleVM struct {
	backend compute.Backend
	id      string
	scope   string
	vm      *models.VM
}

func (h *Handler) consoleVM(r *http.Request) consoleVM {
	if target, ok := r.Context().Value(consoleVMKey{}).(consoleVM); ok {
		return target
	}
	id := chi.URLParam(r, "id")
	return consoleVM{backend: h.compute, id: id, scope: id}
}

func (v consoleVM) domain() (models.VM, error) {
	if v.vm != nil {
		return *v.vm, nil
	}
	return v.backend.GetDomain(v.id)
}

// requireConsoleVM resolves a mixed-backend console target once. The ACL,
// subsequent backend operations, and the ticket scope all use that target.
func (h *Handler) requireConsoleVM(next http.Handler) http.Handler {
	combined, ok := h.compute.(*compute.Combined)
	if !ok {
		return h.requireVMOwnership(next)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		username, role, _ := audit.FromRequest(r)
		hv := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("hv")))
		backend, vm, err := combined.ResolveDomain(chi.URLParam(r, "id"), hv)
		if err != nil || vm.ID == "" {
			if role == models.RoleAdmin {
				jsonErr(w, http.StatusNotFound, "instance not found")
			} else {
				jsonErr(w, http.StatusForbidden, "forbidden: you do not have permission to access this VM")
			}
			return
		}
		if role != models.RoleAdmin {
			meta, err := backend.GetVMMeta(vm.ID)
			if err != nil || !h.canAccessConsoleVM(username, meta) {
				jsonErr(w, http.StatusForbidden, "forbidden: you do not have permission to access this VM")
				return
			}
		}
		// The concrete backend identifies the namespace even when the
		// canonical IDs of a KVM domain and an Incus instance are equal.
		if backend == combined.Secondary() {
			hv = "incus"
		} else {
			hv = "kvm"
		}
		target := consoleVM{backend: backend, id: vm.ID, vm: &vm, scope: hv + ":" + vm.ID}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), consoleVMKey{}, target)))
	})
}

func (h *Handler) canAccessConsoleVM(username string, meta models.VMMeta) bool {
	return (meta.OwnerID != "" && meta.OwnerID == username) ||
		vmHasAnyGroupFromSlice(meta.Groups, h.userAllowedGroups(username)) ||
		vmHasAnyTagFromSlice(meta.Tags, h.userAllowedTags(username))
}

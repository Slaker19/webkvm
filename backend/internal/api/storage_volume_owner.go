package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (h *Handler) SetVolumeOwner(w http.ResponseWriter, r *http.Request) {
	pool, name := chi.URLParam(r, "pool"), chi.URLParam(r, "name")
	for _, s := range []string{pool, name} {
		if s == "" || strings.Contains(s, "..") || strings.ContainsAny(s, `/\`) {
			http.Error(w, "invalid volume name", http.StatusBadRequest)
			return
		}
	}
	var req struct {
		Owner  string   `json:"owner"`
		Groups []string `json:"groups"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if req.Owner != "" {
		if h.userStore == nil {
			http.Error(w, "user store unavailable", http.StatusInternalServerError)
			return
		}
		if _, err := h.userStore.Get(req.Owner); err != nil {
			http.Error(w, "owner not found", http.StatusBadRequest)
			return
		}
	}
	if h.volumeOwners == nil {
		http.Error(w, "volume store unavailable", http.StatusInternalServerError)
		return
	}
	o, ok := h.volumeOwners.Get(pool, name)
	if !ok {
		if h.compute != nil {
			if _, err := h.compute.GetStorageVolume(pool, name); err != nil && isNotFoundError(err) {
				http.Error(w, "volume not found", http.StatusNotFound)
				return
			}
		}
		o.CreatedAt = time.Now().UTC()
	}
	o.Owner = req.Owner
	o.Groups = req.Groups
	if o.Capacity == 0 && h.compute != nil {
		// Record the size so quota accounting can charge this volume
		// without a libvirt call on every check.
		if v, err := h.compute.GetStorageVolume(pool, name); err == nil {
			o.Capacity = v.Capacity
		}
	}
	if err := h.volumeOwners.Set(pool, name, o); err != nil {
		http.Error(w, "failed to save volume owner", http.StatusInternalServerError)
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "storage.volume_owner", pool+"/"+name, map[string]interface{}{"pool": pool, "name": name, "owner": o.Owner}))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(o)
}

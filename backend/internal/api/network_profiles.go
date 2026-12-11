package api

import (
	"net/http"
	"sort"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/netprofiles"
)

func (h *Handler) networkProfileStore() (*netprofiles.Store, error) {
	sharedInitMu.Lock()
	defer sharedInitMu.Unlock()
	if h.netProfiles == nil {
		s, err := netprofiles.Open(h.cfg.DataDir)
		if err != nil {
			return nil, err
		}
		h.netProfiles = s
	}
	return h.netProfiles, nil
}

func (h *Handler) listNetworkProfiles(w http.ResponseWriter, r *http.Request) {
	s, err := h.networkProfileStore()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "cannot open network profiles")
		return
	}
	profiles := s.All()
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].Name < profiles[j].Name })
	jsonResp(w, http.StatusOK, profiles)
}

func (h *Handler) saveNetworkProfile(w http.ResponseWriter, r *http.Request) {
	var p netprofiles.Profile
	if err := decodeBody(r, &p); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := p.Validate(); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name := chi.URLParam(r, "name")
	if name != "" && name != p.Name {
		jsonErr(w, http.StatusBadRequest, "profile name does not match path")
		return
	}
	s, err := h.networkProfileStore()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "cannot open network profiles")
		return
	}
	_, exists := s.Get(p.Name)
	if r.Method == http.MethodPost && exists {
		jsonErr(w, http.StatusConflict, "profile already exists")
		return
	}
	if r.Method == http.MethodPut && !exists {
		jsonErr(w, http.StatusNotFound, "profile not found")
		return
	}
	if err := s.Save(p); err != nil {
		jsonErr(w, http.StatusInternalServerError, "cannot save network profile")
		return
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	jsonResp(w, status, p)
}

func (h *Handler) deleteNetworkProfile(w http.ResponseWriter, r *http.Request) {
	s, err := h.networkProfileStore()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "cannot open network profiles")
		return
	}
	name := chi.URLParam(r, "name")
	if _, ok := s.Get(name); !ok {
		jsonErr(w, http.StatusNotFound, "profile not found")
		return
	}
	if err := s.Delete(name); err != nil {
		jsonErr(w, http.StatusInternalServerError, "cannot delete network profile")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

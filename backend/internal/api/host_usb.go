package api

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

// ListHostUSBDevices returns the USB devices on the host available
// for passthrough. Admin only (wired under /api/host's admin group).
func (h *Handler) ListHostUSBDevices(w http.ResponseWriter, r *http.Request) {
	devs, err := h.compute.ListHostUSBDevices()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonResp(w, http.StatusOK, devs)
}

type usbDeviceRequest struct {
	VendorID  string `json:"vendor_id"`
	ProductID string `json:"product_id"`
}

// validUSBHexID accepts 1-4 hex digits with an optional 0x prefix (16-bit USB
// IDs), rejecting non-hex strings before they reach libvirt XML.
func validUSBHexID(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && strings.EqualFold(s[:2], "0x") {
		s = s[2:]
	}
	if len(s) == 0 || len(s) > 4 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// AttachUSBDevice passes a host USB device through to a VM. Admin only.
func (h *Handler) AttachUSBDevice(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req usbDeviceRequest
	if err := decodeBody(r, &req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.VendorID == "" || req.ProductID == "" {
		jsonErr(w, http.StatusBadRequest, "vendor_id and product_id are required")
		return
	}
	if !validUSBHexID(req.VendorID) || !validUSBHexID(req.ProductID) {
		jsonErr(w, http.StatusBadRequest, "vendor_id and product_id must be 1-4 hex digits (e.g. 0627 or 0x0627)")
		return
	}
	if err := h.compute.AttachUSBDevice(id, req.VendorID, req.ProductID); err != nil {
		msg := strings.ToLower(err.Error())
		switch {
		case strings.Contains(msg, "did not find usb device") || isNotFoundError(err):
			jsonErr(w, http.StatusNotFound, err.Error())
		case strings.Contains(msg, "already in the domain configuration"):
			jsonErr(w, http.StatusConflict, err.Error())
		default:
			h.vmActionErr(w, err, nil)
		}
		return
	}
	h.audit.Log(auditFor(r, "vm.usb_attach", id, map[string]interface{}{"vendor_id": req.VendorID, "product_id": req.ProductID}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "attached"})
}

// DetachUSBDevice removes a previously passed-through USB device from a VM.
// Admin only.
func (h *Handler) DetachUSBDevice(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	vendorID := chi.URLParam(r, "vendorId")
	productID := chi.URLParam(r, "productId")
	if !validUSBHexID(vendorID) || !validUSBHexID(productID) {
		jsonErr(w, http.StatusBadRequest, "vendorId and productId must be 1-4 hex digits")
		return
	}
	if err := h.compute.DetachUSBDevice(id, vendorID, productID); err != nil {
		msg := strings.ToLower(err.Error())
		if isNotFoundError(err) || strings.Contains(msg, "device not found") || strings.Contains(msg, "device not present") {
			jsonErr(w, http.StatusNotFound, err.Error())
		} else {
			h.vmActionErr(w, err, nil)
		}
		return
	}
	h.audit.Log(auditFor(r, "vm.usb_detach", id, map[string]interface{}{"vendor_id": vendorID, "product_id": productID}))
	jsonResp(w, http.StatusOK, map[string]string{"status": "detached"})
}

package api

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"webkvm/internal/audit"
)

// ListAudit returns paginated audit-log entries, newest first. Admin
// only — the log carries every user's actions, IPs, and action detail.
func (h *Handler) ListAudit(w http.ResponseWriter, r *http.Request) {
	if h.audit == nil {
		jsonErr(w, http.StatusServiceUnavailable, "audit log not initialized")
		return
	}
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit <= 0 || limit > 500 {
		limit = 50
	}
	offset, err := strconv.Atoi(r.URL.Query().Get("offset"))
	if err != nil || offset < 0 {
		offset = 0
	}
	opts := audit.ListOptions{
		Q:      r.URL.Query().Get("q"),
		User:   r.URL.Query().Get("user"),
		Action: r.URL.Query().Get("action"),
	}
	entries, total, err := h.audit.List(opts, limit, offset)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonResp(w, http.StatusOK, map[string]any{"entries": entries, "total": total})
}

// ExportAudit exports audit logs as CSV or JSONL.
func (h *Handler) ExportAudit(w http.ResponseWriter, r *http.Request) {
	if h.audit == nil {
		jsonErr(w, http.StatusServiceUnavailable, "audit log not initialized")
		return
	}
	opts := audit.ListOptions{
		Q:      r.URL.Query().Get("q"),
		User:   r.URL.Query().Get("user"),
		Action: r.URL.Query().Get("action"),
	}
	format := r.URL.Query().Get("format")
	entries, _, err := h.audit.List(opts, 5000, 0)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=\"audit-log.csv\"")
		writer := csv.NewWriter(w)
		_ = writer.Write([]string{"Time", "User", "Role", "Action", "Resource", "IP", "Error"})
		for _, e := range entries {
			fields := []string{e.Time, e.User, e.Role, e.Action, e.Resource, e.IP, e.Error}
			for i, field := range fields {
				trimmed := strings.TrimLeft(field, " ")
				if len(trimmed) > 0 && strings.ContainsRune("=+-@\t\r\n", rune(trimmed[0])) {
					fields[i] = "'" + field
				}
			}
			_ = writer.Write(fields)
		}
		writer.Flush()
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"audit-log.jsonl\"")
	for _, e := range entries {
		_ = json.NewEncoder(w).Encode(e)
	}
}

// VerifyAudit checks the audit hash chain and its seal. Admin only.
func (h *Handler) VerifyAudit(w http.ResponseWriter, r *http.Request) {
	if h.audit == nil {
		jsonErr(w, http.StatusServiceUnavailable, "audit log not initialized")
		return
	}
	jsonResp(w, http.StatusOK, audit.Verify(h.audit.Path()))
}

// AuditForward tells how the forwarding to syslog is going. Admin only.
func (h *Handler) AuditForward(w http.ResponseWriter, _ *http.Request) {
	jsonResp(w, http.StatusOK, h.audit.ForwardStatus())
}

package api

import (
	"encoding/csv"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"webkvm/internal/audit"
)

func TestExportAuditCSVProtectsFields(t *testing.T) {
	log, err := audit.New(filepath.Join(t.TempDir(), "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	log.Log(audit.Entry{User: "=1+1", Action: "test", Resource: "a,b\nc", Error: "@formula"})
	h := &Handler{audit: log}
	w := httptest.NewRecorder()
	h.ExportAudit(w, httptest.NewRequest("GET", "/api/audit/export?format=csv", nil))
	rows, err := csv.NewReader(strings.NewReader(w.Body.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[1][1] != "'=1+1" || rows[1][4] != "a,b\nc" || rows[1][6] != "'@formula" {
		t.Fatalf("unexpected CSV rows: %#v", rows)
	}
}

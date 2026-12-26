package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"webkvm/internal/models"
)

func TestRefuseRAMAboveHost(t *testing.T) {
	for _, tc := range []struct {
		ram, total int64
		refuse     bool
	}{{4096, 8192, false}, {8192, 8192, false}, {8193, 8192, true}, {1 << 40, 0, false}} {
		rec := httptest.NewRecorder()
		if got := refuseRAMAboveHost(rec, tc.ram, tc.total); got != tc.refuse {
			t.Errorf("%d of %d MB: refused = %v", tc.ram, tc.total, got)
		}
		if tc.refuse && (rec.Code != 400 || !strings.Contains(rec.Body.String(), `"code":"ram_exceeds_host"`)) {
			t.Errorf("answer = %d %s", rec.Code, rec.Body)
		}
	}
}

func TestEditingRAMIsLimitedByTheHost(t *testing.T) {
	const huge = int64(1) << 40 // MB: more than any host
	for _, tc := range []struct {
		name    string
		current int64
		body    string
		want    int
	}{
		{"above the host", 1024, `{"ram_mb":1099511627776}`, http.StatusBadRequest},
		{"shrinking an oversized VM", huge * 2, `{"vcpus":1,"ram_mb":1099511627776}`, http.StatusOK},
		{"another change to an oversized VM", huge * 2, `{"vcpus":2}`, http.StatusOK},
	} {
		h := &Handler{compute: &updateHardwareBackend{vm: models.VM{ID: "v", Name: "v", Type: "vm", VCPUs: 1, RAMMB: tc.current}}}
		r := chi.NewRouter()
		r.Patch("/vms/{id}", h.UpdateVM)
		req := httptest.NewRequest(http.MethodPatch, "/vms/v", strings.NewReader(tc.body))
		req.Header.Set("X-Role", models.RoleAdmin)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
	}
}

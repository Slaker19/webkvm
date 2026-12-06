package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateHostRAIDRejectsUnsafeMountBeforeDiskOperations(t *testing.T) {
	for _, body := range []string{
		`{"devices":["invalid"],"format":true,"volume_name":"bad\nname"}`,
		`{"devices":["invalid"],"format":true,"mount_point":"/opt/webkvm"}`,
	} {
		w := httptest.NewRecorder()
		(&Handler{}).CreateHostRAID(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "disk path") {
			t.Fatalf("unsafe mount configuration was not rejected first: %d %s", w.Code, w.Body.String())
		}
	}
}

package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"webkvm/internal/auth"
	"webkvm/internal/user"
)

func TestEnable2FAConsumesMatchedStep(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	us, err := user.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		const secret = "JBSWY3DPEHPK3PXP"
		next := time.Now().Add(30 * time.Second)
		code, err := auth.TOTPCodeAt(secret, next)
		if err != nil {
			t.Fatal(err)
		}

		h := &Handler{userStore: us}
		body := `{"secret":` + strconv.Quote(secret) + `,"code":` + strconv.Quote(code) + `}`
		req := httptest.NewRequest(http.MethodPost, "/api/auth/2fa/enable", strings.NewReader(body))
		req.Header.Set("X-User", "admin")
		rr := httptest.NewRecorder()
		h.Enable2FA(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("enrollment status = %d, want 200: %s", rr.Code, rr.Body.String())
		}

		reloaded, err := user.NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		u, err := reloaded.Get("admin")
		if err != nil {
			t.Fatal(err)
		}
		if !u.TOTPEnabled || u.TOTPLastStep != auth.CurrentTOTPStep(next) {
			t.Fatalf("saved enabled=%v and last step=%d, want enabled and step=%d",
				u.TOTPEnabled, u.TOTPLastStep, auth.CurrentTOTPStep(next))
		}
		if ok, err := reloaded.ConsumeTOTP("admin", code); ok || err != nil {
			t.Fatalf("enrollment code should be rejected after reload: ok=%v err=%v", ok, err)
		}
	})
}

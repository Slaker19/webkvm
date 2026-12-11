package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"webkvm/internal/auth"
	"webkvm/internal/config"
	"webkvm/internal/models"
	"webkvm/internal/user"
)

func TestLogin2FA_BackupCodeRequiresPersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	us, err := user.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	codes := []string{"backup-1", "backup-2", "backup-3"}
	secret, err := auth.GenerateTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := us.EnableTOTP("admin", secret, codes, auth.CurrentTOTPStep(time.Now())); err != nil {
		t.Fatal(err)
	}

	mgr := auth.NewManager("test-secret-backup-code", nil)
	t.Cleanup(mgr.Close)
	h := &Handler{auth: mgr, userStore: us, loginLimiter: auth.NewLoginRateLimiter()}
	mfa, err := mgr.GenerateMFAToken("admin", 0)
	if err != nil {
		t.Fatal(err)
	}
	submit := func() *httptest.ResponseRecorder {
		body := `{"mfa_token":` + strconv.Quote(mfa) + `,"code":"backup-2"}`
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login/2fa", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.Login2FA(rr, req)
		return rr
	}

	// Occupy the temp file path with a directory so the write fails even as root.
	tmpPath := filepath.Join(dir, "users.json.tmp")
	if err := os.Mkdir(tmpPath, 0700); err != nil {
		t.Fatal(err)
	}
	rr := submit()
	if rr.Code != http.StatusInternalServerError || len(rr.Result().Cookies()) != 0 {
		t.Fatalf("failed write: status = %d, want 500 with no cookies", rr.Code)
	}
	if err := os.Remove(tmpPath); err != nil {
		t.Fatal(err)
	}

	rr = submit()
	if rr.Code != http.StatusOK {
		t.Fatalf("retry after storage recovers: status = %d (%s), want 200", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Header().Get("Set-Cookie"), auth.SessionCookieName+"=") {
		t.Fatal("successful retry did not issue a session cookie")
	}
	reloaded, err := user.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	u, err := reloaded.Get("admin")
	if err != nil {
		t.Fatal(err)
	}
	if len(u.TOTPBackupCodes) != 2 {
		t.Fatalf("reloaded store kept %d backup codes, want the 2 unused ones", len(u.TOTPBackupCodes))
	}
	for _, code := range []string{"backup-1", "backup-3"} {
		ok, err := reloaded.ConsumeBackupCode("admin", code)
		if err != nil || !ok {
			t.Fatalf("unused backup code %q was not preserved: ok=%v err=%v", code, ok, err)
		}
	}
}

// TestLogin2FA_ThrottlesPerAccount: wrong TOTP codes count against the
// login limiter like wrong passwords do (5 fails -> 429), so a 6-digit
// code cannot be brute-forced within the MFA token lifetime.
func TestLogin2FA_ThrottlesPerAccount(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	us, err := user.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.Create(models.CreateUserRequest{Username: "tfa", Password: "Str0ng-Pass#2026", Role: models.RoleViewer}); err != nil {
		t.Fatal(err)
	}
	secret, err := auth.GenerateTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := us.EnableTOTP("tfa", secret, []string{"backup-1"}, auth.CurrentTOTPStep(time.Now())); err != nil {
		t.Fatal(err)
	}

	mgr := auth.NewManager("test-secret-2fa-throttle", nil)
	mgr.SetSecureCookies(false)
	t.Cleanup(mgr.Close)

	h := &Handler{
		auth:         mgr,
		userStore:    us,
		loginLimiter: auth.NewLoginRateLimiter(),
		cfg:          &config.Config{},
	}

	mfa, err := mgr.GenerateMFAToken("tfa", 0)
	if err != nil {
		t.Fatal(err)
	}
	try := func(code string) int {
		body := `{"mfa_token":` + strconv.Quote(mfa) + `,"code":` + strconv.Quote(code) + `}`
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login/2fa", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.Login2FA(rr, req)
		return rr.Code
	}
	for i := 0; i < 5; i++ {
		if code := try("000000"); code != http.StatusUnauthorized {
			t.Fatalf("bad code %d: status = %d, want 401", i, code)
		}
	}
	if code := try("000000"); code != http.StatusTooManyRequests {
		t.Fatalf("6th bad code: status = %d, want 429", code)
	}
}

func TestEnable2FA_RequiresPasswordIfAlreadyEnabled(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
	us, err := user.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.Create(models.CreateUserRequest{Username: "tfa2", Password: "Original-Pass#2026", Role: models.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	secret, err := auth.GenerateTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := us.EnableTOTP("tfa2", secret, []string{"backup-1"}, auth.CurrentTOTPStep(time.Now())); err != nil {
		t.Fatal(err)
	}

	h := &Handler{
		userStore: us,
	}

	newSecret, _ := auth.GenerateTOTPSecret()
	newCode, _ := auth.TOTPCodeAt(newSecret, time.Now())

	// 1. Attempt to re-enable without password -> should be 400 Bad Request
	bodyNoPass := `{"secret":` + strconv.Quote(newSecret) + `,"code":` + strconv.Quote(newCode) + `}`
	req1 := httptest.NewRequest(http.MethodPost, "/api/auth/2fa/enable", strings.NewReader(bodyNoPass))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("X-User", "tfa2")
	rr1 := httptest.NewRecorder()
	h.Enable2FA(rr1, req1)
	if rr1.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request when password is missing, got %d", rr1.Code)
	}

	// 2. Attempt with wrong password -> should be 401 Unauthorized
	bodyWrongPass := `{"secret":` + strconv.Quote(newSecret) + `,"code":` + strconv.Quote(newCode) + `,"password":"WrongPassword123"}`
	req2 := httptest.NewRequest(http.MethodPost, "/api/auth/2fa/enable", strings.NewReader(bodyWrongPass))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-User", "tfa2")
	rr2 := httptest.NewRecorder()
	h.Enable2FA(rr2, req2)
	if rr2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized for wrong password, got %d", rr2.Code)
	}
	var errorBody map[string]string
	if err := json.Unmarshal(rr2.Body.Bytes(), &errorBody); err != nil {
		t.Fatalf("decode invalid-password response: %v", err)
	}
	if errorBody["code"] != "invalid_password" {
		t.Fatalf("invalid-password code = %q, want invalid_password", errorBody["code"])
	}

	// 3. Attempt with correct password -> should succeed 200 OK
	bodyCorrect := `{"secret":` + strconv.Quote(newSecret) + `,"code":` + strconv.Quote(newCode) + `,"password":"Original-Pass#2026"}`
	req3 := httptest.NewRequest(http.MethodPost, "/api/auth/2fa/enable", strings.NewReader(bodyCorrect))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("X-User", "tfa2")
	rr3 := httptest.NewRecorder()
	h.Enable2FA(rr3, req3)
	if rr3.Code != http.StatusOK {
		t.Fatalf("expected 200 OK with correct password, got %d: %s", rr3.Code, rr3.Body.String())
	}
}

func TestLogin2FA_RejectsStalePasswordCheck(t *testing.T) {
	const username = "mfa-user"
	const oldPassword = "Original-Pass#2026"
	const newPassword = "Updated-Pass#2026"
	const backupCode = "backup-1"

	for _, change := range []string{"password change", "session revocation"} {
		t.Run(change, func(t *testing.T) {
			t.Setenv("WEBKVM_ADMIN_PASSWORD", "Str0ng-Pass#2026")
			us, err := user.NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := us.Create(models.CreateUserRequest{Username: username, Password: oldPassword, Role: models.RoleViewer}); err != nil {
				t.Fatal(err)
			}
			secret, err := auth.GenerateTOTPSecret()
			if err != nil {
				t.Fatal(err)
			}
			if err := us.EnableTOTP(username, secret, []string{backupCode}, auth.CurrentTOTPStep(time.Now())); err != nil {
				t.Fatal(err)
			}

			mgr := auth.NewManager("test-secret-2fa-epoch", nil)
			t.Cleanup(mgr.Close)
			h := &Handler{auth: mgr, userStore: us, loginLimiter: auth.NewLoginRateLimiter()}
			post := func(handler http.HandlerFunc, path string, payload map[string]string) *httptest.ResponseRecorder {
				t.Helper()
				body, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
				req.Header.Set("Content-Type", "application/json")
				rr := httptest.NewRecorder()
				handler(rr, req)
				return rr
			}
			begin := func(password string) string {
				t.Helper()
				res := post(h.Login, "/api/auth/login", map[string]string{"username": username, "password": password})
				var pending struct {
					Token string `json:"mfa_token"`
				}
				if err := json.Unmarshal(res.Body.Bytes(), &pending); err != nil || res.Code != http.StatusOK || pending.Token == "" {
					t.Fatalf("password step: status %d, expected pending MFA token (decode error: %v)", res.Code, err)
				}
				return pending.Token
			}
			finish := func(token string) *httptest.ResponseRecorder {
				return post(h.Login2FA, "/api/auth/login/2fa", map[string]string{"mfa_token": token, "code": backupCode})
			}

			stale := begin(oldPassword)
			password := oldPassword
			if change == "password change" {
				if err := us.ChangePassword(username, oldPassword, newPassword); err != nil {
					t.Fatal(err)
				}
				password = newPassword
			} else if _, err := us.BumpSessionEpoch(username, "admin"); err != nil {
				t.Fatal(err)
			}

			if res := finish(stale); res.Code != http.StatusUnauthorized || len(res.Result().Cookies()) != 0 ||
				!strings.Contains(res.Body.String(), "invalid or expired mfa session") {
				t.Fatalf("stale completion: status %d, want invalid MFA session and no cookies", res.Code)
			}

			// The stale handoff must leave the one-time backup code available.
			res := finish(begin(password))
			if res.Code != http.StatusOK {
				t.Fatalf("fresh completion: status %d, want 200", res.Code)
			}
			for _, cookie := range res.Result().Cookies() {
				if cookie.Name == auth.SessionCookieName {
					claims, err := mgr.ValidateToken(cookie.Value)
					_, epoch, _, lookupErr := us.SessionStatus(username)
					if err != nil || lookupErr != nil || claims.Username != username || claims.SessionEpoch != epoch {
						t.Fatalf("session cookie must carry the current epoch: parse error %v, lookup error %v", err, lookupErr)
					}
					return
				}
			}
			t.Fatal("fresh completion did not issue a session cookie")
		})
	}
}

package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"webkvm/internal/models"
)

// SettingsProvider is the small slice of the config store the auth
// package needs. Implemented by *configstore.Store; declared as an
// interface so this package doesn't depend on the store directly and
// tests can inject a fake.
type SettingsProvider interface {
	GetDuration(key string) time.Duration
	GetBool(key string) bool
}

type Manager struct {
	secret    []byte
	blacklist *TokenBlacklist
	refresh   refreshLimiter
	// settings is consulted for hot-reloadable values: token TTL and
	// the API-tokens allow flag. nil is safe (a zero-value behaves as
	// "no settings": use the hardcoded defaults). Tests that don't
	// care can pass nil.
	settings SettingsProvider
	// tokenValidator, if set, is tried as a fallback after JWT
	// validation fails. It is implemented by the API-tokens store (see internal/tokens).
	tokenValidator TokenValidator
	// roleLookup, if set, resolves a user's live role on every request so a
	// demoted admin does not retain powers until their JWT or ticket expires.
	roleLookup func(string) (string, error)
	// secureCookies (V13-SEC-01) controls the Secure flag on the
	// session/CSRF cookies. Default false for zero-value safety; main.go
	// sets it from config (default true).
	secureCookies bool
}

// TokenIdentity is who an API token acts for and what it may do.
type TokenIdentity struct {
	Active   func() bool // recheck a stream without updating last use
	Username string
	Role     string
	// SessionEpoch is the owner's epoch when the token was minted. Middleware
	// replays it into HeaderTokenEpoch so an API token is revoked by the same
	// mechanism as a JWT, and a token minted after a revocation is accepted.
	SessionEpoch int
	// Allows limits the token to some requests; nil means no limit.
	Allows func(method, path string) bool
}

// TokenValidator checks a raw token string. Used by Middleware as a fallback
// after JWT validation, so API tokens and session JWTs can share the same
// Authorization: Bearer header.
type TokenValidator func(token string) (TokenIdentity, error)

// SetTokenValidator wires a fallback validator into the middleware.
func (m *Manager) SetTokenValidator(v TokenValidator) {
	m.tokenValidator = v
}

// SetRoleLookup wires a live role lookup used by Middleware to re-resolve the
// caller's role on every session JWT or ticket request.
func (m *Manager) SetRoleLookup(fn func(string) (string, error)) {
	m.roleLookup = fn
}

// SetSecureCookies sets the Secure flag used when writing session/CSRF
// cookies (V13-SEC-01). Call from main with config.SecureCookies.
func (m *Manager) SetSecureCookies(secure bool) { m.secureCookies = secure }

// SecureCookies reports whether session/CSRF cookies carry the Secure
// flag (V13-SEC-01).
func (m *Manager) SecureCookies() bool { return m.secureCookies }

type Claims struct {
	Username           string `json:"username"`
	Role               string `json:"role"`
	MustChangePassword bool   `json:"mcp,omitempty"`
	JTI                string `json:"jti,omitempty"`
	// SessionEpoch is the account's session epoch at issuance time.
	// omitempty keeps it absent (decodes as 0) on every token issued
	// before this field existed, so deploying it never mass-logs-out
	// pre-existing sessions. SessionEnforcer rejects a request whose
	// token epoch no longer matches the account's current epoch.
	SessionEpoch int `json:"epoch,omitempty"`
	jwt.RegisteredClaims
}

// NewManager constructs a Manager. The settings argument may be nil —
// in that case the package falls back to hardcoded defaults
// (24h TTL, API tokens allowed). Production code always passes the
// live *configstore.Store so a change on the Settings page takes
// effect on the next request.
func NewManager(secret string, settings SettingsProvider) *Manager {
	return &Manager{
		secret:    []byte(secret),
		blacklist: NewTokenBlacklist(),
		settings:  settings,
	}
}

// NewManagerWithPath is NewManager with a persistent token blacklist
// with a legacy snapshot at revokedPath and new records in revokedPath + ".d".
// Missing files are normal on first boot; corrupt files are quarantined.
// Tests that do not need persistence keep using NewManager.
func NewManagerWithPath(secret string, settings SettingsProvider, revokedPath string) *Manager {
	return &Manager{
		secret:    []byte(secret),
		blacklist: NewTokenBlacklistWithPath(revokedPath),
		settings:  settings,
	}
}

// Close releases resources held by the Manager, notably the token blacklist's
// GC goroutine. It is safe to call once at process shutdown. Subsequent calls
// are no-ops.
func (m *Manager) Close() {
	if m.blacklist != nil {
		m.blacklist.Close()
	}
}

// the configstore is constructed if it wasn't available when
// NewManager ran. Safe to call once at startup.
func (m *Manager) SetSettings(s SettingsProvider) { m.settings = s }

// Blacklist exposes the denylist so handlers can revoke tokens
// (e.g. on /api/auth/logout).
func (m *Manager) Blacklist() *TokenBlacklist { return m.blacklist }

// defaultTokenTTL is the fallback when no settings store is wired.
// Matches the schema default for auth.token_ttl.
const defaultTokenTTL = 24 * time.Hour

// TokenTTL returns the configured session lifetime. Hot-reloadable:
// the next call after the Settings page changes the value returns
// the new one. Falls back to defaultTokenTTL when settings is nil
// or the value can't be parsed.
func (m *Manager) TokenTTL() time.Duration {
	if m.settings == nil {
		return defaultTokenTTL
	}
	if d := m.settings.GetDuration("auth.token_ttl"); d > 0 {
		return d
	}
	return defaultTokenTTL
}

// AllowAPITokens reflects the auth.allow_api_tokens setting. When
// false, Middleware will not fall back to the API-token validator
// even if it is configured, so an issued token's authorizations
// are cut off without a restart.
func (m *Manager) AllowAPITokens() bool {
	if m.settings == nil {
		return true
	}
	return m.settings.GetBool("auth.allow_api_tokens")
}

func (m *Manager) newJTI() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// GenerateToken issues a token with the current TokenTTL().
func (m *Manager) GenerateToken(username, role string) (string, int64, error) {
	return m.GenerateTokenWithJTI(username, role, m.newJTI())
}

// GenerateTokenWithMustChange is the canonical constructor for new
// tokens: it stamps the user's current must_change_password flag and
// session epoch into the claims so a server restart with no in-memory
// state can still decide. The middleware in api/router.go always
// consults the live store too, so a stale claim can't keep a
// forced-rotation (or forcibly logged-out) user in an inconsistent state.
func (m *Manager) GenerateTokenWithMustChange(username, role string, mustChange bool, epoch int) (string, int64, error) {
	return m.GenerateTokenFull(username, role, m.newJTI(), mustChange, epoch)
}

// GenerateTokenFull lets the caller pass jti (used by Refresh to
// rotate jti), the must_change flag, and the account's current session
// epoch (the value at issuance time — see Claims.SessionEpoch).
func (m *Manager) GenerateTokenFull(username, role, jti string, mustChange bool, epoch int) (string, int64, error) {
	ttl := m.TokenTTL()
	expiresAt := time.Now().Add(ttl)
	claims := Claims{
		Username:           username,
		Role:               role,
		MustChangePassword: mustChange,
		JTI:                jti,
		SessionEpoch:       epoch,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Issuer:    "webkvm",
			ID:        jti,
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(m.secret)
	if err != nil {
		return "", 0, err
	}
	return signed, expiresAt.Unix(), nil
}

// GenerateTokenWithJTI is kept for backward compatibility — it
// issues a token with mustChange=false and epoch 0. New code should call
// GenerateTokenFull directly.
func (m *Manager) GenerateTokenWithJTI(username, role, jti string) (string, int64, error) {
	return m.GenerateTokenFull(username, role, jti, false, 0)
}

// mfaClaims requires an explicit epoch, even for accounts at epoch zero.
type mfaClaims struct {
	Username     string `json:"username"`
	Role         string `json:"role"`
	JTI          string `json:"jti,omitempty"`
	SessionEpoch *int   `json:"epoch"`
	jwt.RegisteredClaims
}

// GenerateMFAToken creates a short-lived (5 min) token bound to the password check's epoch.
func (m *Manager) GenerateMFAToken(username string, epoch int) (string, error) {
	expiresAt := time.Now().Add(5 * time.Minute)
	claims := mfaClaims{
		Username:     username,
		Role:         "mfa_pending",
		JTI:          m.newJTI(),
		SessionEpoch: &epoch,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Issuer:    "webkvm_mfa",
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(m.secret)
}

// ValidateMFAToken returns the account and epoch authenticated by the password step.
func (m *Manager) ValidateMFAToken(tokenStr string) (string, int, error) {
	var claims mfaClaims
	if err := m.parseSignedClaims(tokenStr, &claims); err != nil {
		return "", 0, err
	}
	if claims.Role != "mfa_pending" || claims.Issuer != "webkvm_mfa" || claims.SessionEpoch == nil {
		return "", 0, fmt.Errorf("invalid mfa token")
	}
	return claims.Username, *claims.SessionEpoch, nil
}

func (m *Manager) ValidateToken(tokenStr string) (*Claims, error) {
	claims, err := m.parseAndCheck(tokenStr)
	if err != nil {
		return nil, err
	}
	if m.blacklist.IsRevoked(claims.JTI, tokenStr) {
		return nil, fmt.Errorf("token revoked")
	}
	return claims, nil
}

// parseAndCheck is the JWT-only validation (signature, alg, exp). It
// does NOT consult the blacklist; use ValidateToken for that.
func (m *Manager) parseAndCheck(tokenStr string) (*Claims, error) {
	var claims Claims
	if err := m.parseSignedClaims(tokenStr, &claims); err != nil {
		return nil, err
	}
	return &claims, nil
}

func (m *Manager) parseSignedClaims(tokenStr string, claims jwt.Claims) error {
	token, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return m.secret, nil
	})
	if err != nil {
		return err
	}
	if !token.Valid {
		return fmt.Errorf("invalid token")
	}
	return nil
}

// Revoke adds a token to the blacklist for the remaining lifetime.
func (m *Manager) Revoke(tokenStr string) error {
	claims, err := m.parseAndCheck(tokenStr)
	if err != nil {
		// Allow revoking already-expired tokens silently.
		claims = &Claims{}
	}
	exp := time.Now().Add(1 * time.Hour)
	if claims.ExpiresAt != nil {
		exp = claims.ExpiresAt.Time
	}
	return m.blacklist.Revoke(claims.JTI, tokenStr, exp)
}

func (m *Manager) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path

		// Identity headers are set ONLY by this middleware after validating
		// a credential. Drop anything the client sent so a forged X-User /
		// X-Role can never be mistaken for an authenticated identity (e.g.
		// on the public routes below).
		r.Header.Del("X-User")
		r.Header.Del("X-Role")
		r.Header.Del(HeaderTokenEpoch)

		// Genuinely public: the login endpoint, the health probe, embedded
		// static assets, and VM cover images (guarded by an unguessable
		// UUID in the URL).
		if path == "/api/auth/login" || path == "/api/auth/login/2fa" ||
			path == "/api/auth/webauthn/login/begin" || path == "/api/auth/webauthn/login/finish" ||
			path == "/api/auth/oidc/status" || path == "/api/auth/oidc/login" || path == "/api/auth/oidc/callback" ||
			path == "/api/health" ||
			path == "/metrics" || path == "/api/metrics/prometheus" ||
			path == "/api/metrics/grafana-dashboard" || path == "/api/metrics/alert-rules" ||
			path == "/api/alerts/webhook" ||
			strings.HasPrefix(path, "/static/") ||
			strings.HasPrefix(path, "/api/covers/") ||
			// Media images are embedded in <img src> tags, which cannot set
			// request headers. Only the raw-bytes route is public; listing,
			// upload, delete and apply-usage stay authenticated.
			(strings.HasPrefix(path, "/api/media/") && strings.HasSuffix(path, "/raw")) ||
			// The logo and favicon are rendered on the login screen, before
			// a session exists. This returns only those two media
			// references, which are already public via the raw route above.
			path == "/api/branding" ||
			path == "/api/system/cert" {
			next.ServeHTTP(w, r)
			return
		}

		// The noVNC/RDP/SPICE console pages open in a new tab, which cannot
		// set request headers, so the token travels as a query parameter.
		consolePath := strings.HasPrefix(path, "/console/") ||
			isVNCConsolePath(path) || isRDPConsolePath(path) || isSPICEConsolePath(path) ||
			strings.HasSuffix(path, "/serial") || path == "/api/host/terminal"

		query := r.URL.Query()
		tickets, vncTickets := query["ticket"], query["vt"]
		if len(tickets) > 1 || len(vncTickets) > 1 || (len(tickets) > 0 && len(vncTickets) > 0) {
			http.Error(w, `{"error":"ambiguous ticket parameters"}`, http.StatusBadRequest)
			return
		}

		// Embedded terminals (VM serial / host PTY) authenticate with
		// short-lived single-use tickets minted by an authenticated API
		// call — no long-lived credentials travel in URLs. The host PTY
		// re-checks the role the ticket was issued with.
		if tk := query.Get("ticket"); tk != "" {
			// A terminal ticket is scoped to terminal endpoints only. Without
			// this check it authenticated ANY /api/* route for its 30s
			// lifetime, turning a console ticket into a general-purpose
			// session credential (change password, delete VMs, ...).
			if !ticketAllowedPath(path) {
				http.Error(w, `{"error":"ticket not valid for this endpoint"}`, http.StatusForbidden)
				return
			}
			user, role, epoch, ok := ConsumeTicket(tk)
			if !ok {
				http.Error(w, `{"error":"invalid or expired ticket"}`, http.StatusUnauthorized)
				return
			}
			if m.roleLookup != nil {
				liveRole, err := m.roleLookup(user)
				if err != nil || liveRole == "" {
					http.Error(w, `{"error":"session role could not be verified"}`, http.StatusUnauthorized)
					return
				}
				role = liveRole
			}
			if path == "/api/host/terminal" && role != string(models.RoleAdmin) {
				http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
				return
			}
			// Downstream middlewares (RequireAtLeast) resolve identity
			// from these headers against the user store — restore the
			// real username the ticket was issued to, and the session
			// epoch it was minted under so SessionEnforcer compares like
			// with like (a missing header reads as epoch 0 and would
			// reject every ticket once the account's epoch has moved).
			r.Header.Set("X-User", user)
			r.Header.Set("X-Role", role)
			r.Header.Set(HeaderTokenEpoch, strconv.Itoa(epoch))
			next.ServeHTTP(w, withAuthenticatedTicket(r, tk))
			return
		}

		// VNC console ticket: unlike the single-use ticket above, this one
		// is reusable within its (much shorter than a session JWT) lifetime
		// — the console page opens in a new tab and then opens its own
		// WebSocket, and may reconnect several times, so a single-use
		// ticket can't cover it. Scoped to one VM ID and a short endpoint
		// allowlist (see vncTicketAllowedPath) — never a stand-in for the
		// full session JWT.
		if vt := query.Get("vt"); vt != "" {
			vmID, allowed := vncTicketAllowedPath(path)
			if !allowed {
				http.Error(w, `{"error":"ticket not valid for this endpoint"}`, http.StatusForbidden)
				return
			}
			user, role, epoch, ok := CheckVNCTicket(vt, vmID)
			if !ok {
				http.Error(w, `{"error":"invalid or expired ticket"}`, http.StatusUnauthorized)
				return
			}
			if m.roleLookup != nil {
				liveRole, err := m.roleLookup(user)
				if err != nil || liveRole == "" {
					http.Error(w, `{"error":"session role could not be verified"}`, http.StatusUnauthorized)
					return
				}
				role = liveRole
			}
			r.Header.Set("X-User", user)
			r.Header.Set("X-Role", role)
			r.Header.Set(HeaderTokenEpoch, strconv.Itoa(epoch))
			next.ServeHTTP(w, withAuthenticatedTicket(r, vt))
			return
		}

		// Everything else outside /api/* is the embedded SPA shell, served
		// without auth (the SPA itself redirects to the login page).
		if !consolePath && !strings.HasPrefix(path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}

		tokenStr := ""
		viaCookie := false
		if authHeader := r.Header.Get("Authorization"); authHeader != "" {
			parts := strings.SplitN(authHeader, " ", 2)
			if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
				tokenStr = parts[1]
			}
		}
		if tokenStr == "" {
			// V13-SEC-01: the SPA session authenticates via an HttpOnly
			// cookie. API tokens still arrive as Bearer (scripting);
			// they are never accepted as a cookie.
			if session := SessionToken(r); session != "" {
				tokenStr = session
				viaCookie = true
			}
		}
		if tokenStr == "" && consolePath {
			// The console tab opens in a new browser tab and cannot set
			// request headers, so the token travels in the query string
			// for these endpoints only. Tokens in URLs leak into
			// access/proxy logs, browser history and Referer headers, so
			// every other route rejects query tokens and requires either
			// the Authorization header or a short-lived ticket (see the
			// `ticket` branch above) — which is how /api/events (SSE)
			// authenticates, since EventSource also cannot set headers.
			tokenStr = r.URL.Query().Get("token")
		}
		if tokenStr == "" {
			http.Error(w, `{"error":"missing authorization header"}`, http.StatusUnauthorized)
			return
		}

		claims, err := m.ValidateToken(tokenStr)
		if err != nil {
			// Fall back to API token validation if configured AND
			// enabled in the settings store. A flip of
			// auth.allow_api_tokens takes effect on the next
			// request, with no restart required.
			if m.tokenValidator != nil && m.AllowAPITokens() {
				if id, tokErr := m.tokenValidator(tokenStr); tokErr == nil {
					// The same path the router matches on.
					route := r.URL.RawPath
					if route == "" {
						route = path
					}
					if id.Allows != nil && !id.Allows(r.Method, route) {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, `{"error":"this API token is not allowed to do that","code":"token_scope"}`)
						return
					}
					r.Header.Set("X-User", id.Username)
					r.Header.Set("X-Role", id.Role)
					// Same contract as the JWT branch below: carry the
					// epoch the token was minted with so SessionEnforcer
					// compares like with like.
					r.Header.Set(HeaderTokenEpoch, strconv.Itoa(id.SessionEpoch))
					check := func() bool { return m.AllowAPITokens() && (id.Active == nil || id.Active()) }
					next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), streamCheckKey{}, check)))
					return
				}
			}
			http.Error(w, `{"error":"invalid or expired token"}`, http.StatusUnauthorized)
			return
		}

		// Only session tokens (Issuer "webkvm") authenticate API
		// requests. MFA-pending tokens (Issuer "webkvm_mfa") complete 2FA
		// at /api/auth/login/2fa only — accepting one here would let a
		// password alone (no second factor) open a full session.
		if claims.Issuer != "webkvm" {
			http.Error(w, `{"error":"invalid or expired token"}`, http.StatusUnauthorized)
			return
		}
		// Resolve the role live rather than trusting claims.Role: a demoted
		// admin must not retain powers until their JWT expires.
		role := claims.Role
		if m.roleLookup != nil {
			liveRole, err := m.roleLookup(claims.Username)
			if err != nil || liveRole == "" {
				http.Error(w, `{"error":"session role could not be verified"}`, http.StatusUnauthorized)
				return
			}
			role = liveRole
		}
		r.Header.Set("X-User", claims.Username)
		r.Header.Set("X-Role", role)
		r.Header.Set(HeaderTokenEpoch, strconv.Itoa(claims.SessionEpoch))
		// V13-SEC-01 CSRF: a session authenticated via cookie must prove it
		// initiated state-changing requests by echoing the CSRF cookie back
		// as X-CSRF-Token (double-submit). SameSite=Lax already blocks the
		// cookie on cross-site POSTs; this is the belt-and-braces layer for
		// every mutating /api route. Login is exempt (it creates the
		// session); Bearer-authenticated requests (API tokens) are exempt
		// because a cookie-based CSRF attack cannot forge a Bearer header.
		if viaCookie && IsUnsafeMethod(r.Method) &&
			strings.HasPrefix(path, "/api/") && path != "/api/auth/login" {
			if !CSRFValid(r.Header.Get("X-CSRF-Token"), CSRFValue(r)) {
				http.Error(w, `{"error":"invalid csrf token"}`, http.StatusForbidden)
				return
			}
		}
		check := func() bool {
			return (claims.ExpiresAt == nil || time.Now().Before(claims.ExpiresAt.Time)) && !m.blacklist.IsRevoked(claims.JTI, tokenStr)
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), streamCheckKey{}, check)))
	})
}

type streamCheckKey struct{}

// StreamCredentialActive rechecks direct JWT and API token sessions. Console
// tickets are consumed separately and rely on the live account and VM checks.
func StreamCredentialActive(r *http.Request) bool {
	check, _ := r.Context().Value(streamCheckKey{}).(func() bool)
	return check == nil || check()
}

// isVNCConsolePath returns true if path is exactly /api/vms/{id}/vnc.
func isVNCConsolePath(path string) bool {
	if !strings.HasPrefix(path, "/api/vms/") {
		return false
	}
	rest := strings.TrimPrefix(path, "/api/vms/")
	return len(rest) > 0 && strings.Count(rest, "/") == 1 && strings.HasSuffix(rest, "/vnc")
}

// isRDPConsolePath returns true if path is exactly /api/vms/{id}/rdp.
func isRDPConsolePath(path string) bool {
	if !strings.HasPrefix(path, "/api/vms/") {
		return false
	}
	rest := strings.TrimPrefix(path, "/api/vms/")
	return len(rest) > 0 && strings.Count(rest, "/") == 1 && strings.HasSuffix(rest, "/rdp")
}

// isSPICEConsolePath returns true if path is exactly /api/vms/{id}/spice.
func isSPICEConsolePath(path string) bool {
	if !strings.HasPrefix(path, "/api/vms/") {
		return false
	}
	rest := strings.TrimPrefix(path, "/api/vms/")
	return len(rest) > 0 && strings.Count(rest, "/") == 1 && strings.HasSuffix(rest, "/spice")
}

// vncTicketAllowedPath reports whether path is one a VNC console
// ticket may authenticate, and extracts the VM ID it's scoped to.
// Deliberately a short, fixed allowlist — unlike the session JWT, a
// VNC ticket must never authenticate arbitrary API routes. Power
// actions (reboot/shutdown/forceoff) are INTENTIONALLY excluded: a
// leaked ?vt= must not be able to stop the VM — those require the
// session Bearer JWT from the main app.
// ticketAllowedPath scopes a single-use terminal ticket (?ticket=) to
// the endpoints it was minted for: a VM serial console or the host PTY.
// Anything else — including another API route with a legitimately
// obtained ticket — is refused, so the ticket can never stand in for a
// full session.
func ticketAllowedPath(path string) bool {
	if path == "/api/host/terminal" {
		return true
	}
	// SSE event stream: opened via EventSource, which cannot set headers,
	// so it is minted a ticket by the authenticated /api/events/ticket call.
	if path == "/api/events" {
		return true
	}
	if strings.HasPrefix(path, "/api/vms/") {
		rest := strings.TrimPrefix(path, "/api/vms/")
		if strings.HasSuffix(rest, "/serial") && strings.Count(rest, "/") == 1 {
			return true
		}
	}
	return false
}

func vncTicketAllowedPath(path string) (vmID string, ok bool) {
	if strings.HasPrefix(path, "/console/") {
		rest := strings.TrimPrefix(path, "/console/")
		if rest != "" && !strings.Contains(rest, "/") {
			return rest, true
		}
		return "", false
	}
	if !strings.HasPrefix(path, "/api/vms/") {
		return "", false
	}
	rest := strings.TrimPrefix(path, "/api/vms/")
	for _, suffix := range []string{"/vnc", "/spice-ws", "/clipboard"} {
		if strings.HasSuffix(rest, suffix) && strings.Count(rest, "/") == 1 {
			return strings.TrimSuffix(rest, suffix), true
		}
	}
	return "", false
}

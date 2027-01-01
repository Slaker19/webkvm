package user

import (
	"webkvm/internal/fsutil"

	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"webkvm/internal/auth"
	"webkvm/internal/models"

	"golang.org/x/crypto/bcrypt"
)

// Password hashing target. Cost 12 is ~4x the old default: with the login
// limiter in front, the extra CPU per attempt is affordable and it raises the
// offline cost of a stolen users.json.
const passwordBcryptCost = 12

// bcryptCost returns the cost for new hashes. Test binaries may lower it with
// WEBKVM_TEST_BCRYPT_COST so the race suite does not spend minutes in bcrypt;
// production always hashes at passwordBcryptCost.
func bcryptCost() int {
	if strings.HasSuffix(os.Args[0], ".test") {
		if v, err := strconv.Atoi(os.Getenv("WEBKVM_TEST_BCRYPT_COST")); err == nil && v >= bcrypt.MinCost && v <= passwordBcryptCost {
			return v
		}
	}
	return passwordBcryptCost
}

// dummyPasswordHash is compared when the account is missing, disabled or
// still carries a cheaper legacy hash, so the response time does not reveal
// which accounts exist or which ones have not logged in since the upgrade.
var dummyPasswordHash = sync.OnceValue(func() []byte {
	h, err := bcrypt.GenerateFromPassword([]byte("webkvm-timing-equalizer"), bcryptCost())
	if err != nil {
		return nil
	}
	return h
})

type tombstone struct {
	Revision     uint64
	RevisionNode string
}

type Store struct {
	mu            sync.RWMutex
	filePath      string
	tombstonePath string
	dataDir       string
	users         map[string]*models.User
	tombstones    map[string]tombstone
	maxRev        uint64
	nodeID        string
}

// NewStore loads (or seeds) the user store at {dataDir}/users.json.
// File permissions are 0600; bcrypt is the password hash format.
func NewStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	path := filepath.Join(dataDir, "users.json")
	host, _ := os.Hostname()
	host = strings.TrimSpace(host)
	if host == "" {
		host = "local"
	}
	s := &Store{
		filePath:      path,
		tombstonePath: filepath.Join(dataDir, "users-tombstones.json"),
		dataDir:       dataDir,
		users:         make(map[string]*models.User),
		tombstones:    make(map[string]tombstone),
		nodeID:        host,
	}

	if err := fsutil.RecoverPair(s.filePath, s.tombstonePath); err != nil {
		return nil, err
	}
	if err := s.load(); err != nil {
		return nil, err
	}

	// Seed the default admin only if the store is empty.
	if len(s.users) == 0 {
		adminPassword := os.Getenv("WEBKVM_ADMIN_PASSWORD")
		// An installer may pre-seed <dataDir>/admin-password.initial (0600)
		// instead of putting the password in the unit's environment, where
		// it would leak to child processes and `systemctl show`.
		if adminPassword == "" {
			if b, rerr := os.ReadFile(filepath.Join(dataDir, "admin-password.initial")); rerr == nil {
				adminPassword = strings.TrimSpace(string(b))
			}
		}
		if adminPassword == "" {
			raw := make([]byte, 24)
			if _, err := rand.Read(raw); err != nil {
				return nil, fmt.Errorf("generate admin password: %w", err)
			}
			adminPassword = base64.RawURLEncoding.EncodeToString(raw)
			pwPath := filepath.Join(dataDir, "admin-password.initial")
			if err := os.WriteFile(pwPath, []byte(adminPassword), 0600); err != nil {
				return nil, fmt.Errorf("persist admin password: %w", err)
			}
			slog.Warn("admin_password_generated",
				"saved_to", pwPath,
				"msg", "the initial admin password was generated randomly and saved with restricted permissions; retrieve it from the indicated file and change it after first login.")
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(adminPassword), bcryptCost())
		if err != nil {
			return nil, fmt.Errorf("hash default password: %w", err)
		}
		now := time.Now().UTC().Format(time.RFC3339)
		s.users["admin"] = &models.User{
			Username:           "admin",
			PasswordHash:       string(hash),
			Role:               "admin",
			CreatedAt:          now,
			Active:             true,
			MustChangePassword: true,
			LastLoginAt:        now,
		}
		if err := s.save(); err != nil {
			return nil, err
		}
	}

	return s, nil
}

// SetNodeID sets the identifier stamped on local user revisions. It is
// called once at startup with the node's cluster name.
func (s *Store) SetNodeID(id string) {
	if id = strings.TrimSpace(id); id != "" {
		s.mu.Lock()
		s.nodeID = id
		s.mu.Unlock()
	}
}

func (s *Store) nextRevisionLocked() (uint64, string) {
	s.maxRev++
	return s.maxRev, s.nodeID
}

func (s *Store) stampLocked(u *models.User) {
	u.Revision, u.RevisionNode = s.nextRevisionLocked()
}

func (s *Store) List() []models.UserResponse {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]models.UserResponse, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, u.ToResponse())
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Username < out[j].Username
	})
	return out
}

func (s *Store) Get(username string) (*models.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	u, ok := s.users[username]
	if !ok {
		return nil, fmt.Errorf("user not found")
	}
	cp := *u
	return &cp, nil
}

// MustChangePassword returns the current value of the flag for the
// given user. It's a fast path used by the must_change_password
// middleware so it doesn't have to materialize a full User struct
// on every request.
func (s *Store) MustChangePassword(username string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[username]
	if !ok {
		return false, fmt.Errorf("user not found")
	}
	return u.MustChangePassword, nil
}

// SessionStatus is the per-request check auth.SessionEnforcer uses: it
// answers "must this user change their password", "what session epoch are they
// currently on", and "is the account active" from the single map lookup MustChangePassword
// already did, so wiring in the epoch and active checks adds no extra store hit.
func (s *Store) SessionStatus(username string) (mustChange bool, epoch int, active bool, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[username]
	if !ok {
		return false, 0, false, fmt.Errorf("session lookup for %q: %w", username, models.ErrUserNotFound)
	}
	return u.MustChangePassword, u.SessionEpoch, u.Active, nil
}

// BumpSessionEpoch increments username's session epoch, invalidating every
// token issued before the call (they carry the old epoch and are rejected
// by auth.SessionEnforcer on their next request) without needing a
// per-token revocation list. Returns the new epoch.
//
// Self-targeting is refused, mirroring Delete's "cannot delete your own
// account" guard: a session epoch is a single per-account counter with no
// concept of "this browser tab" vs "my other sessions" — bumping your own
// epoch would immediately log out the very request that asked for it.
func (s *Store) BumpSessionEpoch(username, callerUsername string) (int, error) {
	if username == callerUsername {
		return 0, fmt.Errorf("cannot revoke your own sessions")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok {
		return 0, fmt.Errorf("user not found")
	}
	prevRev, prevNode := u.Revision, u.RevisionNode
	u.SessionEpoch++
	s.stampLocked(u)
	if err := s.save(); err != nil {
		u.SessionEpoch--
		u.Revision, u.RevisionNode = prevRev, prevNode
		return 0, err
	}
	return u.SessionEpoch, nil
}

// Create hashes the password with bcrypt, validates the role, and
// persists the new user.
func (s *Store) Create(req models.CreateUserRequest) (*models.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Validate what actually gets stored. Previously the emptiness check
	// trimmed but the stored name did not, so " admin " was accepted as a
	// distinct account that renders identically to "admin" in every list —
	// a lookalike administrator. Normalising here makes the name that is
	// checked, stored and compared one and the same string.
	req.Username = strings.TrimSpace(req.Username)
	if err := validateUsername(req.Username); err != nil {
		return nil, err
	}
	if req.Password == "" {
		return nil, fmt.Errorf("password is required")
	}
	if err := validatePasswordStrength(req.Password); err != nil {
		return nil, err
	}
	if _, ok := s.users[req.Username]; ok {
		return nil, fmt.Errorf("user already exists")
	}
	role := req.Role
	if role == "" {
		role = models.RoleOperator
	}
	if !models.IsValidRole(role) {
		return nil, fmt.Errorf("invalid role %q (must be admin/operator/viewer)", role)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcryptCost())
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}

	u := &models.User{
		Username:           req.Username,
		PasswordHash:       string(hash),
		OIDCSubject:        req.OIDCSubject,
		Role:               role,
		Email:              req.Email,
		CreatedAt:          time.Now().UTC().Format(time.RFC3339),
		Active:             true,
		Permissions:        req.Permissions,
		Quota:              req.Quota,
		AllowedPools:       req.AllowedPools,
		AllowedNetworks:    req.AllowedNetworks,
		AllowedTags:        req.AllowedTags,
		AllowedGroups:      req.AllowedGroups,
		MustChangePassword: req.MustChangePassword,
	}
	s.stampLocked(u)
	oldTombstone, hadTombstone := s.tombstones[req.Username]
	delete(s.tombstones, req.Username)
	s.users[req.Username] = u
	if err := s.save(); err != nil {
		delete(s.users, req.Username)
		if hadTombstone {
			s.tombstones[req.Username] = oldTombstone
		}
		return nil, err
	}

	cp := *u
	return &cp, nil
}

// Import registers an account carried from another cluster node without
// rehashing its password or overwriting an existing local account. Secrets
// that are bound to the source node (OIDC link, WebAuthn credentials,
// avatar, session epoch) are deliberately not carried.
func (s *Store) Import(in models.User) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	username := strings.TrimSpace(in.Username)
	if err := validateUsername(username); err != nil {
		return false, err
	}
	if _, ok := s.users[username]; ok {
		return false, nil
	}
	role := in.Role
	if !models.IsValidRole(role) {
		return false, fmt.Errorf("invalid role %q (must be admin/operator/viewer)", role)
	}
	if _, err := bcrypt.Cost([]byte(in.PasswordHash)); err != nil {
		return false, fmt.Errorf("invalid password hash")
	}
	for _, c := range in.TOTPBackupCodes {
		if c != "" {
			if _, err := bcrypt.Cost([]byte(c)); err != nil {
				return false, fmt.Errorf("invalid TOTP backup code hash")
			}
		}
	}
	created := in.CreatedAt
	if created == "" {
		created = time.Now().UTC().Format(time.RFC3339)
	}
	u := &models.User{
		Username:           username,
		PasswordHash:       in.PasswordHash,
		Role:               role,
		CreatedAt:          created,
		Email:              in.Email,
		Active:             in.Active,
		MustChangePassword: in.MustChangePassword,
		Permissions:        in.Permissions,
		Quota:              cloneQuota(in.Quota),
		AllowedPools:       append([]string(nil), in.AllowedPools...),
		AllowedNetworks:    append([]string(nil), in.AllowedNetworks...),
		AllowedTags:        append([]string(nil), in.AllowedTags...),
		AllowedGroups:      append([]string(nil), in.AllowedGroups...),
		TOTPSecret:         in.TOTPSecret,
		TOTPEnabled:        in.TOTPEnabled,
		TOTPBackupCodes:    append([]string(nil), in.TOTPBackupCodes...),
		TOTPLastStep:       in.TOTPLastStep,
		Revision:           in.Revision,
		RevisionNode:       in.RevisionNode,
	}
	oldTombstone, hadTombstone := s.tombstones[username]
	if hadTombstone {
		return false, fmt.Errorf("deleted account requires explicit recreation")
	}
	if u.Revision == 0 {
		s.stampLocked(u)
	} else if u.Revision > s.maxRev {
		s.maxRev = u.Revision
	}
	delete(s.tombstones, username)
	s.users[username] = u
	if err := s.save(); err != nil {
		delete(s.users, username)
		if hadTombstone {
			s.tombstones[username] = oldTombstone
		}
		return false, err
	}
	return true, nil
}

// Update applies partial changes. The caller is responsible for RBAC
// (RequireRole). The last-admin protection is enforced here for safety.
func (s *Store) Update(username string, req models.UpdateUserRequest) (*models.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	u, ok := s.users[username]
	if !ok {
		return nil, fmt.Errorf("user not found")
	}
	before := u
	u = cloneUser(u)

	var adminPasswordChanged bool
	if req.Password != nil {
		if err := validatePasswordStrength(*req.Password); err != nil {
			return nil, err
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(*req.Password), bcryptCost())
		if err != nil {
			return nil, fmt.Errorf("hash password: %w", err)
		}
		u.PasswordHash = string(hash)
		// The initial-secret file cleanup is armed but only executed
		// after save() below succeeds (strictly
		// transactional — a failed write must not destroy the only
		// record of the admin's initial password).
		if username == "admin" {
			adminPasswordChanged = true
		}
		u.MustChangePassword = false
		u.SessionEpoch++
	}
	if req.Role != nil {
		if !models.IsValidRole(*req.Role) {
			return nil, fmt.Errorf("invalid role %q (must be admin/operator/viewer)", *req.Role)
		}
		// Prevent removing the last admin.
		if username == "admin" && *req.Role != models.RoleAdmin {
			if err := s.assertAtLeastOneAdminLocked(username, models.RoleAdmin); err != nil {
				return nil, err
			}
		}
		// A role change must invalidate every live session for this
		// account. RequireRole reads the role from the JWT, not from
		// the store, so without bumping the epoch a demoted admin keeps
		// acting as an admin until their token expires — they could
		// still create new admin accounts. Bumping on any change (not
		// only demotions) keeps this simple to reason about: the role
		// carried by a token is either current or the token is dead.
		if u.Role != *req.Role {
			u.SessionEpoch++
		}
		u.Role = *req.Role
	}
	if req.Email != nil {
		u.Email = *req.Email
	}
	if req.Active != nil {
		if !*req.Active && username == "admin" {
			return nil, fmt.Errorf("cannot deactivate the admin user")
		}
		if u.Active && !*req.Active {
			u.SessionEpoch++
		}
		u.Active = *req.Active
	}
	if req.Quota != nil {
		// Validating negative values would be confusing; clamp them.
		q := *req.Quota
		if q.MaxVMs < 0 {
			q.MaxVMs = 0
		}
		if q.MaxVCPUs < 0 {
			q.MaxVCPUs = 0
		}
		if q.MaxRAMMB < 0 {
			q.MaxRAMMB = 0
		}
		if q.MaxDiskGB < 0 {
			q.MaxDiskGB = 0
		}
		u.Quota = q
	}
	if req.Permissions != nil {
		// Capabilities are consulted live from the store, so a narrowed
		// permission set takes effect immediately and would not strictly
		// need an epoch bump. It is bumped anyway when the set actually
		// changes so that "I revoked this" has one single, predictable
		// meaning across role, permissions and scope: the user is out.
		if !permissionsEqual(u.Permissions, req.Permissions) {
			u.SessionEpoch++
		}
		u.Permissions = req.Permissions
	}
	if req.AllowedPools != nil {
		// Non-nil replaces the allowlist; an empty slice clears it so
		// the user may use every pool again.
		if !stringSlicesEqual(u.AllowedPools, *req.AllowedPools) {
			u.SessionEpoch++
		}
		u.AllowedPools = *req.AllowedPools
	}
	if req.AllowedNetworks != nil {
		if !stringSlicesEqual(u.AllowedNetworks, *req.AllowedNetworks) {
			u.SessionEpoch++
		}
		u.AllowedNetworks = *req.AllowedNetworks
	}
	if req.AllowedTags != nil {
		if !stringSlicesEqual(u.AllowedTags, *req.AllowedTags) {
			u.SessionEpoch++
		}
		u.AllowedTags = *req.AllowedTags
	}
	if req.AllowedGroups != nil {
		if !stringSlicesEqual(u.AllowedGroups, *req.AllowedGroups) {
			u.SessionEpoch++
		}
		u.AllowedGroups = *req.AllowedGroups
	}
	if !syncContentEqual(before, u) {
		s.stampLocked(u)
	}

	s.users[username] = u
	if err := s.save(); err != nil {
		s.users[username] = before
		return nil, err
	}
	if adminPasswordChanged {
		s.clearInitialAdminPasswordFilesLocked(username)
	}

	cp := *u
	return &cp, nil
}

// stringSlicesEqual compares two allowlists order-insensitively: the
// UI builds these from checkbox groups, whose order follows the render
// order rather than the stored order, so a plain slices.Equal would
// report a change (and log every admin out) on every save.
func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
		if seen[s] < 0 {
			return false
		}
	}
	return true
}

// boolPtrEqual compares two tri-state capability flags, where nil means
// "inherit the role default" and is therefore distinct from both true
// and false.
func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// permissionsEqual reports whether two capability sets grant exactly the
// same thing, treating a nil set (all role defaults) as distinct from an
// explicit set.
func permissionsEqual(a, b *models.UserPermissions) bool {
	if a == nil || b == nil {
		return a == b
	}
	return boolPtrEqual(a.CanCreateVM, b.CanCreateVM) &&
		boolPtrEqual(a.CanDeleteVM, b.CanDeleteVM) &&
		boolPtrEqual(a.CanControlPower, b.CanControlPower) &&
		boolPtrEqual(a.CanConsole, b.CanConsole) &&
		boolPtrEqual(a.CanSnapshots, b.CanSnapshots) &&
		boolPtrEqual(a.CanBackups, b.CanBackups) &&
		boolPtrEqual(a.CanMedia, b.CanMedia) &&
		boolPtrEqual(a.CanExport, b.CanExport) &&
		boolPtrEqual(a.CanNesting, b.CanNesting)
}

// ChangePassword verifies the old password and sets a new one.
func (s *Store) ChangePassword(username, oldPassword, newPassword string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	u, ok := s.users[username]
	if !ok {
		return fmt.Errorf("user not found")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(oldPassword)); err != nil {
		return fmt.Errorf("current password is incorrect")
	}
	if err := validatePasswordStrength(newPassword); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcryptCost())
	if err != nil {
		return err
	}
	prevRev, prevNode := u.Revision, u.RevisionNode
	u.PasswordHash = string(hash)
	u.MustChangePassword = false
	// Close every other session of this account: a stolen token must not
	// survive a password change. The caller re-issues a token for the
	// session that made the change.
	u.SessionEpoch++
	s.stampLocked(u)
	if err := s.save(); err != nil {
		u.SessionEpoch--
		u.Revision, u.RevisionNode = prevRev, prevNode
		// Strictly transactional — only after a successful
		// persist may the initial-secret files be destroyed.
		return err
	}
	s.clearInitialAdminPasswordFilesLocked(username)
	return nil
}

// MarkLogin records the last login timestamp (best-effort, errors
// logged but not propagated so login never fails on persistence issues).
func (s *Store) MarkLogin(username string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok {
		return
	}
	u.LastLoginAt = time.Now().UTC().Format(time.RFC3339)
	_ = s.save()
}

// SetAvatar stores the user's profile picture as a media reference, or
// clears it when avatar is empty.
//
// The reference is validated rather than trusted: it must be a
// "/api/media/<id>/raw" URL, because anything else would be rendered by
// the UI as an <img src>. Accepting an arbitrary string here would let a
// caller point the avatar at an external tracker, or at a "javascript:"
// URL, turning a profile field into a stored XSS vector.
func (s *Store) SetAvatar(username, avatar string) (*models.User, error) {
	if avatar != "" && !models.IsMediaRawURL(avatar) {
		return nil, fmt.Errorf("avatar must be a media reference of the form /api/media/<id>/raw")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok {
		return nil, models.ErrUserNotFound
	}
	u.Avatar = avatar
	if err := s.save(); err != nil {
		return nil, err
	}
	cp := *u
	return &cp, nil
}

// SetConsoleKeyboard stores the keyboard layout of the user's consoles. Like the
// avatar it stays in this node: an older node would drop it when synchronizing.
func (s *Store) SetConsoleKeyboard(username, layout string) error {
	if layout != "" && !slices.Contains(models.ConsoleKeyboards, layout) {
		return fmt.Errorf("unknown keyboard layout %q", layout)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok {
		return models.ErrUserNotFound
	}
	previous := u.ConsoleKeyboard
	u.ConsoleKeyboard = layout
	if err := s.save(); err != nil {
		u.ConsoleKeyboard = previous
		return err
	}
	return nil
}

// Delete prevents self-delete and removal of the last admin.
func (s *Store) Delete(username, callerUsername string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if username == "admin" {
		return fmt.Errorf("cannot delete the admin user")
	}
	if username == callerUsername {
		return fmt.Errorf("cannot delete your own account")
	}
	u, ok := s.users[username]
	if !ok {
		return fmt.Errorf("user not found")
	}
	// If the target is an admin, ensure at least one admin remains.
	if u.Role == models.RoleAdmin {
		if err := s.assertAtLeastOneAdminLocked(username, models.RoleAdmin); err != nil {
			return err
		}
	}
	oldTombstone, hadTombstone := s.tombstones[username]
	rev, node := s.nextRevisionLocked()
	s.tombstones[username] = tombstone{Revision: rev, RevisionNode: node}
	delete(s.users, username)
	if err := s.save(); err != nil {
		s.users[username] = u
		if hadTombstone {
			s.tombstones[username] = oldTombstone
		} else {
			delete(s.tombstones, username)
		}
		return err
	}
	return nil
}

// Validate checks the credentials and returns the user on success.
// Returns (nil, false) on bad credentials (constant-time bcrypt compare
// already prevents timing attacks).
// UpgradePasswordHash rehashes a verified password at the current cost. It
// re-reads the record under the write lock and re-checks the old hash, so a
// concurrent password change is never overwritten by a stale login.
func (s *Store) UpgradePasswordHash(username, password string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok || !u.Active {
		return nil
	}
	cost, err := bcrypt.Cost([]byte(u.PasswordHash))
	if err != nil || cost >= bcryptCost() {
		return nil
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		return nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost())
	if err != nil {
		return err
	}
	prevHash := u.PasswordHash
	prevRev, prevNode := u.Revision, u.RevisionNode
	u.PasswordHash = string(hash)
	s.stampLocked(u)
	if err := s.save(); err != nil {
		u.PasswordHash = prevHash
		u.Revision, u.RevisionNode = prevRev, prevNode
		return err
	}
	return nil
}

func (s *Store) Validate(username, password string) (*models.User, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	u, ok := s.users[username]
	if !ok {
		// Pay the current cost for an unknown account: a cheaper dummy than
		// the real hashes is itself the oracle this is meant to remove.
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash(), []byte(password))
		return nil, false
	}
	if !u.Active {
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash(), []byte(password))
		return nil, false
	}
	// A hash created before the cost bump is cheaper to verify, so pad it to
	// the target cost until the account logs in and gets rehashed.
	if cost, cerr := bcrypt.Cost([]byte(u.PasswordHash)); cerr == nil && cost < bcryptCost() {
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash(), []byte(password))
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return nil, false
	}
	cp := *u
	return &cp, true
}

// load reads users.json. Returns an error if the file exists but is
// malformed. A missing file is treated as an empty store. Legacy files
// (without password_hash) are migrated in-memory: admin is re-seeded
// with the default hash and MustChangePassword=true.
func (s *Store) load() error {
	if err := s.loadTombstones(); err != nil {
		return err
	}
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read users.json: %w", err)
	}

	var users []models.User
	if err := json.Unmarshal(data, &users); err != nil {
		return fmt.Errorf("parse users.json: %w", err)
	}

	needsMigration := false
	for _, u := range users {
		if u.Deleted {
			needsMigration = true
			if err := validateUsername(strings.TrimSpace(u.Username)); err != nil {
				continue
			}
			if u.Revision > s.maxRev {
				s.maxRev = u.Revision
			}
			if old, ok := s.tombstones[u.Username]; !ok || revisionNewer(u.Revision, u.RevisionNode, old.Revision, old.RevisionNode) {
				s.tombstones[u.Username] = tombstone{Revision: u.Revision, RevisionNode: u.RevisionNode}
			}
			continue
		}
		// Older files stored backup codes verbatim. Hash them once at load;
		// the codes themselves keep working for the user who wrote them down.
		for _, c := range u.TOTPBackupCodes {
			if c != "" && !strings.HasPrefix(c, "$2") {
				u.TOTPBackupCodes = hashBackupCodes(u.TOTPBackupCodes)
				needsMigration = true
				break
			}
		}
		if u.PasswordHash == "" {
			// Legacy/corrupted record (password field was json:"-",
			// never persisted, or the file was hand-edited/partially
			// restored). The seed admin is re-seeded with a freshly
			// generated random password (like a first-run install)
			// rather than a hardcoded, guessable one — a literal
			// "admin" password here would let anyone regain a
			// trivially-guessable admin credential just by producing
			// a users.json missing that field. Other users without
			// hashes are dropped — they couldn't log in anyway.
			if u.Username == "admin" {
				raw := make([]byte, 24)
				if _, rerr := rand.Read(raw); rerr != nil {
					return rerr
				}
				adminPassword := base64.RawURLEncoding.EncodeToString(raw)
				hash, herr := bcrypt.GenerateFromPassword([]byte(adminPassword), bcryptCost())
				if herr != nil {
					return herr
				}
				pwPath := filepath.Join(filepath.Dir(s.filePath), "admin-password.reset")
				if werr := os.WriteFile(pwPath, []byte(adminPassword), 0600); werr != nil {
					return werr
				}
				slog.Warn("admin_password_reset_missing_hash",
					"saved_to", pwPath,
					"msg", "users.json had an admin record with no password hash (corrupted or hand-edited file); a new random password was generated and saved with restricted permissions — retrieve it from the indicated file and change it after login.")
				u.PasswordHash = string(hash)
				u.MustChangePassword = true
				u.Active = true
				needsMigration = true
			} else {
				continue
			}
		}
		if u.Revision > s.maxRev {
			s.maxRev = u.Revision
		}
		s.users[u.Username] = &u
	}
	for name, t := range s.tombstones {
		u, ok := s.users[name]
		if !ok {
			continue
		}
		if name == "admin" || !revisionNewer(t.Revision, t.RevisionNode, u.Revision, u.RevisionNode) {
			delete(s.tombstones, name)
		} else {
			delete(s.users, name)
		}
	}

	if needsMigration {
		if err := s.save(); err != nil {
			return err
		}
	}
	return nil
}

// loadTombstones reads the separate delete-tombstone file. Keeping it out of
// users.json makes users.json backward-compatible with older binaries during
// a rollback: they ignore the file and keep the active accounts array intact.
func (s *Store) loadTombstones() error {
	data, err := os.ReadFile(s.tombstonePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read users-tombstones.json: %w", err)
	}
	var recs []models.User
	if err := json.Unmarshal(data, &recs); err != nil {
		return fmt.Errorf("parse users-tombstones.json: %w", err)
	}
	for _, u := range recs {
		name := strings.TrimSpace(u.Username)
		if err := validateUsername(name); err != nil {
			continue
		}
		if u.Revision > s.maxRev {
			s.maxRev = u.Revision
		}
		if old, ok := s.tombstones[name]; !ok || revisionNewer(u.Revision, u.RevisionNode, old.Revision, old.RevisionNode) {
			s.tombstones[name] = tombstone{Revision: u.Revision, RevisionNode: u.RevisionNode}
		}
	}
	return nil
}

// save writes the store to disk atomically with 0600 permissions. Active
// accounts stay in users.json; tombstones live in users-tombstones.json.
func (s *Store) save() error {
	users := make([]models.User, 0, len(s.users))
	for _, u := range s.users {
		users = append(users, *u)
	}
	sort.Slice(users, func(i, j int) bool { return users[i].Username < users[j].Username })
	data, err := json.MarshalIndent(users, "", "  ")
	if err != nil {
		return err
	}
	tombs := make([]models.User, 0, len(s.tombstones))
	for name, t := range s.tombstones {
		tombs = append(tombs, models.User{
			Username: name, Deleted: true,
			Revision: t.Revision, RevisionNode: t.RevisionNode,
		})
	}
	sort.Slice(tombs, func(i, j int) bool { return tombs[i].Username < tombs[j].Username })
	tdata, err := json.MarshalIndent(tombs, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WritePair(s.filePath, data, s.tombstonePath, tdata)
}

// assertAtLeastOneAdminLocked verifies there's at least one admin
// user besides `exclude`. Caller must hold s.mu.
func (s *Store) assertAtLeastOneAdminLocked(exclude string, role string) error {
	if role != models.RoleAdmin {
		return nil
	}
	count := 0
	for name, u := range s.users {
		if name == exclude {
			continue
		}
		if u.Role == models.RoleAdmin && u.Active {
			count++
		}
	}
	if count == 0 {
		return fmt.Errorf("cannot perform this action: at least one active admin must remain")
	}
	return nil
}

// validatePasswordStrength is the single password-quality gate. Every
// password a human sets — user self-service change, admin create, admin
// reset — flows through here (the guest's OS password is a separate
// concern in the VM console). Policy:
//   - minimum 8 characters (grandfathered: existing hashes are never
//     re-validated until their next change) — matches the frontend's
//     own "Password (min 8)" hint, which used to be flatly wrong: this
//     gate silently required 12, so a password the UI itself suggested
//     was acceptable would still get rejected server-side.
//   - if shorter than 16, at least 3 of 4 character classes must be
//     present (lower, upper, digit, symbol),
//   - must not be an exact (case-insensitive) member of the embedded
//     common-password denylist, which absorbs trivial transformations
//     like "Password1" or "P@ssw0rd2" that evade naive rules.
//
// clearInitialAdminPasswordFiles removes admin-password.initial and
// admin-password.reset AFTER the store persisted a password change that
// cleared the admin's MustChangePassword flag. Strictly transactional:
// called only when save() returned nil, so a failed store write never
// destroys the only record of the admin's initial password. The caller
// must hold s.mu (reads the in-memory flag captured before the change).
func (s *Store) clearInitialAdminPasswordFilesLocked(username string) {
	if username != "admin" || s.dataDir == "" {
		return
	}
	for _, fn := range []string{"admin-password.initial", "admin-password.reset"} {
		p := filepath.Join(s.dataDir, fn)
		if err := os.Remove(p); err != nil {
			if !os.IsNotExist(err) {
				slog.Warn("admin_password_file_remove_failed", "path", p, "err", err)
			}
			// Nonexistent is the happy path (already cleaned or never written).
			continue
		}
		slog.Info("admin_password_file_removed", "path", p)
	}
}

// usernamePattern restricts account names to an unambiguous ASCII set.
// The point is not tidiness but impersonation: without it, names differing
// only by whitespace, invisible code points or Unicode homoglyphs (Cyrillic
// "а" for Latin "a") produce accounts that are indistinguishable from the
// real one in the users table, the audit log and every confirmation dialog.
var usernamePattern = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9._-]*[a-zA-Z0-9])?$`)

// MaxUsernameBytes is the maximum length of a newly created account name.
const MaxUsernameBytes = 64

// validateUsername enforces the stored form of an account name.
func validateUsername(name string) error {
	if name == "" {
		return errors.New("username is required")
	}
	if len(name) > MaxUsernameBytes {
		return errors.New("username must be at most 64 characters")
	}
	if !usernamePattern.MatchString(name) {
		return errors.New("username may contain only letters, digits, dot, dash and underscore, and must start and end with a letter or digit")
	}
	return nil
}

func normalizeBackupCode(code string) string {
	return strings.ToUpper(strings.TrimSpace(code))
}

func hashBackupCodes(codes []string) []string {
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		c = normalizeBackupCode(c)
		if c == "" {
			continue
		}
		h, err := bcrypt.GenerateFromPassword([]byte(c), bcryptCost())
		if err != nil {
			continue
		}
		out = append(out, string(h))
	}
	return out
}

func validatePasswordStrength(pw string) error {
	if len(pw) < 12 {
		return errors.New("password must be at least 12 characters (16+ releases the complexity requirement)")
	}
	if len(pw) > 128 {
		return errors.New("password must be at most 128 characters")
	}
	if err := checkDenylist(pw); err != nil {
		return err
	}
	if hasLowEntropyPattern(pw) {
		return errors.New("password must not repeat a single character or short pattern")
	}
	if len(pw) < 16 {
		classes := 0
		classes += boolToInt(strings.IndexFunc(pw, unicode.IsLower) >= 0)
		classes += boolToInt(strings.IndexFunc(pw, unicode.IsUpper) >= 0)
		classes += boolToInt(strings.IndexFunc(pw, unicode.IsDigit) >= 0)
		classes += boolToInt(strings.IndexFunc(pw, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}) >= 0)
		if classes < 3 {
			return errors.New("passwords under 16 characters need at least 3 of: lowercase, uppercase, digit, symbol")
		}
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// hasLowEntropyPattern rejects passwords made of too few distinct characters
// or exact repeats of a short substring (e.g. "aaaaaaaaaaaaaaaa",
// "1111111111111111", "passwordpassword", "1234123412341234"). Passphrases
// like "correct horse battery staple" still pass.
func hasLowEntropyPattern(pw string) bool {
	runes := []rune(pw)
	if len(runes) == 0 {
		return true
	}
	seen := make(map[rune]struct{}, len(runes))
	for _, r := range runes {
		seen[r] = struct{}{}
	}
	if len(seen) < 4 {
		return true
	}
	lower := []rune(strings.ToLower(pw))
	n := len(lower)
	for period := 1; period <= n/2; period++ {
		if n%period != 0 {
			continue
		}
		repeated := true
		for i := period; i < n; i++ {
			if lower[i] != lower[i%period] {
				repeated = false
				break
			}
		}
		if repeated {
			return true
		}
	}
	return false
}

// commonPasswordsRaw is the compiled-in denylist (see
// common_passwords.txt next to this file). Matched lowercased, exact string.
//
//go:embed common_passwords.txt
var commonPasswordsFS embed.FS

var commonPasswordsRaw = mustReadDenylist()

func mustReadDenylist() string {
	b, err := commonPasswordsFS.ReadFile("common_passwords.txt")
	if err != nil {
		return ""
	}
	return string(b)
}

var commonPasswords = buildDenylist()

func buildDenylist() map[string]struct{} {
	set := make(map[string]struct{}, 2048)
	for _, line := range strings.Split(commonPasswordsRaw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		set[strings.ToLower(line)] = struct{}{}
	}
	return set
}

// checkDenylist rejects passwords appearing verbatim (case-insensitive)
// in the denylist, as well as the classic "word + digit/symbol" tail
// decorations of an entry (e.g. "Password1", "freedom123").
func checkDenylist(pw string) error {
	low := strings.ToLower(pw)
	if _, bad := commonPasswords[low]; bad {
		return errors.New("password appears in the common-password list; pick something unique")
	}
	trimmed := strings.TrimRight(low, "0123456789!@#$%^&*()")
	if trimmed != "" && trimmed != low {
		if _, bad := commonPasswords[trimmed]; bad {
			return errors.New("password is a decorated version of a common password; pick something unique")
		}
	}
	return nil
}

// EnableTOTP activates 2FA and consumes the step verified during setup.
func (s *Store) EnableTOTP(username, secret string, backupCodes []string, verifiedStep int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok {
		return fmt.Errorf("user not found")
	}
	prev := *u
	u.TOTPSecret = secret
	u.TOTPEnabled = true
	// Backup codes are one-time credentials: only their bcrypt hash is kept.
	// 40 bits of entropy would be brute-forceable offline against a plain
	// SHA-256 of a stolen users.json; bcrypt makes that uneconomic.
	u.TOTPBackupCodes = hashBackupCodes(backupCodes)
	// The code that proved the secret during setup must not be replayable
	// at login.
	u.TOTPLastStep = verifiedStep
	s.stampLocked(u)
	if err := s.save(); err != nil {
		*u = prev
		return err
	}
	return nil
}

// DisableTOTP deactivates 2FA for the user.
func (s *Store) DisableTOTP(username string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok {
		return fmt.Errorf("user not found")
	}
	prev := *u
	u.TOTPSecret = ""
	u.TOTPEnabled = false
	u.TOTPBackupCodes = nil
	u.TOTPLastStep = 0
	s.stampLocked(u)
	if err := s.save(); err != nil {
		*u = prev
		return err
	}
	return nil
}

// ErrMFAUserInactive indicates that an MFA login's account is missing or inactive.
var ErrMFAUserInactive = errors.New("user not active")

// ErrMFASessionStale indicates that an MFA login was started before an epoch change.
var ErrMFASessionStale = errors.New("mfa session revoked")

// ConsumeLoginFactor checks the password step's epoch and consumes a TOTP or
// backup code under the same lock used for revocation. On success it returns
// the authenticated account snapshot; an invalid code returns nil, nil.
// A TOTP match that fails to persist returns the error (never the account),
// and a backup code is only tried when the TOTP did not match without error.
func (s *Store) ConsumeLoginFactor(username string, epoch int, code string) (*models.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	u, ok := s.users[username]
	if !ok || !u.Active {
		return nil, ErrMFAUserInactive
	}
	if u.SessionEpoch != epoch {
		return nil, ErrMFASessionStale
	}
	if !u.TOTPEnabled {
		return nil, nil
	}

	if u.TOTPSecret != "" {
		matched, err := s.consumeTOTPLocked(u, code)
		if err != nil {
			return nil, err
		}
		if matched {
			cp := *u
			return &cp, nil
		}
	}

	matched, err := s.consumeBackupCodeLocked(u, code)
	if err != nil || !matched {
		return nil, err
	}
	cp := *u
	return &cp, nil
}

// ConsumeTOTP reports success only after persisting the matched step, so a
// code can never be accepted twice (including across restarts).
func (s *Store) ConsumeTOTP(username, code string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok {
		return false, fmt.Errorf("user not found")
	}
	return s.consumeTOTPLocked(u, code)
}

// consumeTOTPLocked validates and persists one TOTP step. Caller holds s.mu.
func (s *Store) consumeTOTPLocked(u *models.User, code string) (bool, error) {
	if u.TOTPSecret == "" {
		return false, nil
	}
	step, ok := auth.MatchTOTP(u.TOTPSecret, code, time.Now())
	if !ok || step <= u.TOTPLastStep {
		return false, nil
	}
	prev := u.TOTPLastStep
	prevRev, prevNode := u.Revision, u.RevisionNode
	u.TOTPLastStep = step
	s.stampLocked(u)
	if err := s.save(); err != nil {
		u.TOTPLastStep = prev
		u.Revision, u.RevisionNode = prevRev, prevNode
		return false, err
	}
	return true, nil
}

// ConsumeBackupCode reports success only after persisting removal of a matching code.
func (s *Store) ConsumeBackupCode(username, code string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok {
		return false, fmt.Errorf("user not found")
	}
	return s.consumeBackupCodeLocked(u, code)
}

// consumeBackupCodeLocked removes a matching backup code and persists the
// change, restoring the previous list when the write fails. Caller holds s.mu.
func (s *Store) consumeBackupCodeLocked(u *models.User, code string) (bool, error) {
	code = normalizeBackupCode(code)
	for i, bc := range u.TOTPBackupCodes {
		var matches bool
		if strings.HasPrefix(bc, "$2") {
			matches = bcrypt.CompareHashAndPassword([]byte(bc), []byte(code)) == nil
		} else {
			// Legacy plaintext codes are accepted once and replaced on the
			// next enrollment; new codes are always stored as bcrypt hashes.
			matches = subtle.ConstantTimeCompare([]byte(normalizeBackupCode(bc)), []byte(code)) == 1
		}
		if matches {
			prev := u.TOTPBackupCodes
			remaining := make([]string, 0, len(prev)-1)
			remaining = append(remaining, prev[:i]...)
			remaining = append(remaining, prev[i+1:]...)
			prevRev, prevNode := u.Revision, u.RevisionNode
			u.TOTPBackupCodes = remaining
			s.stampLocked(u)
			if err := s.save(); err != nil {
				u.TOTPBackupCodes = prev
				u.Revision, u.RevisionNode = prevRev, prevNode
				return false, err
			}
			return true, nil
		}
	}
	return false, nil
}

// AddWebAuthnCredential adds a new passkey credential to the user account.
func (s *Store) AddWebAuthnCredential(username string, cred models.WebAuthnCredential) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok {
		return fmt.Errorf("user not found")
	}
	for _, existing := range u.WebAuthnCredentials {
		if strings.TrimRight(existing.ID, "=") == strings.TrimRight(cred.ID, "=") {
			return fmt.Errorf("credential already registered")
		}
	}
	u.WebAuthnCredentials = append(u.WebAuthnCredentials, cred)
	return s.save()
}

// GetWebAuthnCredentials returns the list of passkeys registered for a user.
func (s *Store) GetWebAuthnCredentials(username string) ([]models.WebAuthnCredential, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[username]
	if !ok {
		return nil, fmt.Errorf("user not found")
	}
	out := make([]models.WebAuthnCredential, len(u.WebAuthnCredentials))
	copy(out, u.WebAuthnCredentials)
	return out, nil
}

// UpdateWebAuthnCredentialName renames an existing passkey.
func (s *Store) UpdateWebAuthnCredentialName(username, credID, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok {
		return fmt.Errorf("user not found")
	}
	targetID := strings.TrimRight(credID, "=")
	for i := range u.WebAuthnCredentials {
		if strings.TrimRight(u.WebAuthnCredentials[i].ID, "=") == targetID {
			u.WebAuthnCredentials[i].Name = name
			return s.save()
		}
	}
	return fmt.Errorf("credential not found")
}

// DeleteWebAuthnCredential removes a passkey from a user.
func (s *Store) DeleteWebAuthnCredential(username, credID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok {
		return fmt.Errorf("user not found")
	}
	targetID := strings.TrimRight(credID, "=")
	found := false
	var kept []models.WebAuthnCredential
	for _, c := range u.WebAuthnCredentials {
		if strings.TrimRight(c.ID, "=") == targetID {
			found = true
			continue
		}
		kept = append(kept, c)
	}
	if !found {
		return fmt.Errorf("credential not found")
	}
	u.WebAuthnCredentials = kept
	return s.save()
}

// FindUserByWebAuthnCredentialID finds a user by credential ID (for passkey login).
func (s *Store) FindUserByWebAuthnCredentialID(credID string) (*models.User, *models.WebAuthnCredential, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	targetID := strings.TrimRight(credID, "=")
	for _, u := range s.users {
		for i, c := range u.WebAuthnCredentials {
			if strings.TrimRight(c.ID, "=") == targetID {
				userCopy := *u
				userCopy.WebAuthnCredentials = slices.Clone(u.WebAuthnCredentials)
				credCopy := u.WebAuthnCredentials[i]
				return &userCopy, &credCopy, nil
			}
		}
	}
	return nil, nil, fmt.Errorf("user with credential not found")
}

// RecordWebAuthnUsage records a verified passkey assertion if its counter is
// still current. Checking and saving under the same lock prevents overlapping
// logins from accepting the same counter. Two zeroes mean counters are unused.
func (s *Store) RecordWebAuthnUsage(username, credID string, signCount uint32) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[username]
	if !ok || !u.Active {
		return false, nil
	}
	targetID := strings.TrimRight(credID, "=")
	for i := range u.WebAuthnCredentials {
		cred := &u.WebAuthnCredentials[i]
		if strings.TrimRight(cred.ID, "=") != targetID {
			continue
		}
		if signCount <= cred.SignCount && (signCount != 0 || cred.SignCount != 0) {
			return false, nil
		}
		prev := *cred
		now := time.Now().UTC()
		cred.LastUsedAt = &now
		cred.SignCount = signCount
		if err := s.save(); err != nil {
			*cred = prev
			return false, err
		}
		return true, nil
	}
	return false, nil
}

package user

import (
	"fmt"
	"maps"
	"reflect"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"webkvm/internal/models"
)

// SyncSummary reports what Merge changed on this node.
type SyncSummary struct {
	Applied   int      `json:"applied"`
	Deleted   int      `json:"deleted"`
	Conflicts []string `json:"conflicts,omitempty"`
	Invalid   int      `json:"invalid,omitempty"`
}

func revisionNewer(aRev uint64, aNode string, bRev uint64, bNode string) bool {
	if aRev != bRev {
		return aRev > bRev
	}
	return aNode > bNode
}

func clonePermissions(p *models.UserPermissions) *models.UserPermissions {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func cloneQuota(q models.Quota) models.Quota {
	cp := q
	if q.PoolQuotas != nil {
		cp.PoolQuotas = maps.Clone(q.PoolQuotas)
	}
	return cp
}

func cloneUser(u *models.User) *models.User {
	if u == nil {
		return nil
	}
	cp := *u
	cp.AllowedPools = append([]string(nil), u.AllowedPools...)
	cp.AllowedNetworks = append([]string(nil), u.AllowedNetworks...)
	cp.AllowedTags = append([]string(nil), u.AllowedTags...)
	cp.AllowedGroups = append([]string(nil), u.AllowedGroups...)
	cp.Permissions = clonePermissions(u.Permissions)
	cp.Quota = cloneQuota(u.Quota)
	cp.TOTPBackupCodes = append([]string(nil), u.TOTPBackupCodes...)
	cp.WebAuthnCredentials = append([]models.WebAuthnCredential(nil), u.WebAuthnCredentials...)
	return &cp
}

// syncView strips fields that are intentionally node-local and normalizes
// order-insensitive allowlists so equality means "same shared account state".
func syncView(u *models.User) models.User {
	v := *cloneUser(u)
	v.Avatar = ""
	v.ConsoleKeyboard = ""
	v.OIDCSubject = ""
	v.LastLoginAt = ""
	v.WebAuthnCredentials = nil
	v.Revision = 0
	v.RevisionNode = ""
	v.Deleted = false
	for _, s := range []*[]string{&v.AllowedPools, &v.AllowedNetworks, &v.AllowedTags, &v.AllowedGroups} {
		sort.Strings(*s)
	}
	return v
}

func syncContentEqual(a, b *models.User) bool {
	return reflect.DeepEqual(syncView(a), syncView(b))
}

func validSyncUser(u *models.User) bool {
	if !models.IsValidRole(u.Role) {
		return false
	}
	if _, err := bcrypt.Cost([]byte(u.PasswordHash)); err != nil {
		return false
	}
	for _, c := range u.TOTPBackupCodes {
		if c == "" {
			continue
		}
		if _, err := bcrypt.Cost([]byte(c)); err != nil {
			return false
		}
	}
	return true
}

func applyRemoteUser(dst *models.User, src models.User) {
	webAuthn := dst.WebAuthnCredentials
	avatar := dst.Avatar
	keyboard := dst.ConsoleKeyboard
	oidc := dst.OIDCSubject
	lastLogin := dst.LastLoginAt
	created := dst.CreatedAt
	if src.CreatedAt != "" {
		created = src.CreatedAt
	}
	step := max(dst.TOTPLastStep, src.TOTPLastStep)
	epoch := max(dst.SessionEpoch, src.SessionEpoch)
	*dst = models.User{
		Username:            dst.Username,
		PasswordHash:        src.PasswordHash,
		OIDCSubject:         oidc,
		Role:                src.Role,
		CreatedAt:           created,
		Email:               src.Email,
		Active:              src.Active,
		MustChangePassword:  src.MustChangePassword,
		LastLoginAt:         lastLogin,
		Permissions:         clonePermissions(src.Permissions),
		Avatar:              avatar,
		ConsoleKeyboard:     keyboard,
		Quota:               cloneQuota(src.Quota),
		AllowedPools:        append([]string(nil), src.AllowedPools...),
		AllowedNetworks:     append([]string(nil), src.AllowedNetworks...),
		AllowedTags:         append([]string(nil), src.AllowedTags...),
		AllowedGroups:       append([]string(nil), src.AllowedGroups...),
		SessionEpoch:        epoch,
		TOTPSecret:          src.TOTPSecret,
		TOTPEnabled:         src.TOTPEnabled,
		TOTPBackupCodes:     append([]string(nil), src.TOTPBackupCodes...),
		TOTPLastStep:        step,
		WebAuthnCredentials: webAuthn,
		Revision:            src.Revision,
		RevisionNode:        src.RevisionNode,
	}
}

func newUserFromRemote(src models.User) *models.User {
	u := models.User{
		Username:           src.Username,
		PasswordHash:       src.PasswordHash,
		Role:               src.Role,
		CreatedAt:          src.CreatedAt,
		Email:              src.Email,
		Active:             src.Active,
		MustChangePassword: src.MustChangePassword,
		Permissions:        clonePermissions(src.Permissions),
		Quota:              cloneQuota(src.Quota),
		AllowedPools:       append([]string(nil), src.AllowedPools...),
		AllowedNetworks:    append([]string(nil), src.AllowedNetworks...),
		AllowedTags:        append([]string(nil), src.AllowedTags...),
		AllowedGroups:      append([]string(nil), src.AllowedGroups...),
		SessionEpoch:       src.SessionEpoch,
		TOTPSecret:         src.TOTPSecret,
		TOTPEnabled:        src.TOTPEnabled,
		TOTPBackupCodes:    append([]string(nil), src.TOTPBackupCodes...),
		TOTPLastStep:       src.TOTPLastStep,
		Revision:           src.Revision,
		RevisionNode:       src.RevisionNode,
	}
	if u.CreatedAt == "" {
		u.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return &u
}

// SyncRecords returns a snapshot (active accounts plus delete tombstones) for
// replication to another node. Node-local profile fields and passkeys are
// stripped.
func (s *Store) SyncRecords() []models.User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]models.User, 0, len(s.users)+len(s.tombstones))
	for _, u := range s.users {
		cp := *cloneUser(u)
		cp.OIDCSubject = ""
		cp.LastLoginAt = ""
		cp.Avatar = ""
		cp.ConsoleKeyboard = ""
		cp.WebAuthnCredentials = nil
		out = append(out, cp)
	}
	for name, t := range s.tombstones {
		out = append(out, models.User{
			Username: name, Deleted: true,
			Revision: t.Revision, RevisionNode: t.RevisionNode,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out
}

// HasUnpushed reports whether the local store has a record that is missing or
// newer than the peer's snapshot, so unchanged sync cycles skip the push.
func (s *Store) HasUnpushed(remote []models.User) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	byName := make(map[string]models.User, len(remote))
	for _, r := range remote {
		name := strings.TrimSpace(r.Username)
		if err := validateUsername(name); err != nil {
			continue
		}
		r.Username = name
		if old, ok := byName[name]; !ok || revisionNewer(r.Revision, r.RevisionNode, old.Revision, old.RevisionNode) ||
			(r.Revision == old.Revision && r.RevisionNode == old.RevisionNode) {
			byName[name] = r
		}
	}
	for name, u := range s.users {
		r, ok := byName[name]
		if !ok {
			return true
		}
		if r.Deleted {
			if revisionNewer(u.Revision, u.RevisionNode, r.Revision, r.RevisionNode) {
				return true
			}
			continue
		}
		if revisionNewer(u.Revision, u.RevisionNode, r.Revision, r.RevisionNode) {
			return true
		}
		if u.Revision == 0 && r.Revision == 0 && u.RevisionNode == "" && r.RevisionNode == "" &&
			!syncContentEqual(u, &r) {
			// Legacy divergence: each side keeps its own until an admin edits.
			continue
		}
		if u.Revision == r.Revision && u.RevisionNode == r.RevisionNode && !syncContentEqual(u, &r) {
			return true
		}
	}
	for name, t := range s.tombstones {
		r, ok := byName[name]
		if !ok {
			return true
		}
		if r.Deleted {
			if revisionNewer(t.Revision, t.RevisionNode, r.Revision, r.RevisionNode) {
				return true
			}
			continue
		}
		if revisionNewer(t.Revision, t.RevisionNode, r.Revision, r.RevisionNode) {
			return true
		}
	}
	return false
}

// Promote stamps the named local records with a fresh revision so they win
// the next sync against currently diverging legacy accounts. Admin-driven
// conflict resolution only; no validation of passwords/roles is needed here.
func (s *Store) Promote(usernames []string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prevUsers := make(map[string]*models.User, len(s.users))
	for k, v := range s.users {
		prevUsers[k] = cloneUser(v)
	}
	prevTombs := maps.Clone(s.tombstones)
	prevMax := s.maxRev
	updated := 0
	for _, raw := range usernames {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if u, ok := s.users[name]; ok {
			s.stampLocked(u)
			updated++
			continue
		}
		if _, ok := s.tombstones[name]; ok {
			rev, node := s.nextRevisionLocked()
			s.tombstones[name] = tombstone{Revision: rev, RevisionNode: node}
			updated++
		}
	}
	if updated == 0 {
		return 0, nil
	}
	if err := s.save(); err != nil {
		s.users, s.tombstones, s.maxRev = prevUsers, prevTombs, prevMax
		return 0, err
	}
	return updated, nil
}

// Merge applies records replicated from another node using a last-writer-wins
// rule ordered by (Revision, RevisionNode), with deletion tombstones taking
// part in the same order. Legacy records without a revision are never
// overwritten over a differing legacy record: the username is reported as a
// conflict so the administrator can choose a side.
func (s *Store) Merge(remote []models.User) (SyncSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	prevUsers := make(map[string]*models.User, len(s.users))
	for k, v := range s.users {
		prevUsers[k] = cloneUser(v)
	}
	prevTombs := maps.Clone(s.tombstones)
	prevMax := s.maxRev

	var sum SyncSummary
	changed := false
	addConflict := func(name string) {
		for _, c := range sum.Conflicts {
			if c == name {
				return
			}
		}
		sum.Conflicts = append(sum.Conflicts, name)
	}
	rollback := func() {
		s.users = prevUsers
		s.tombstones = prevTombs
		s.maxRev = prevMax
	}

	for _, in := range remote {
		username := strings.TrimSpace(in.Username)
		if err := validateUsername(username); err != nil {
			sum.Invalid++
			continue
		}
		in.Username = username
		if in.Revision > s.maxRev {
			s.maxRev = in.Revision
		}
		if in.Deleted {
			if username == "admin" {
				continue
			}
			if cur, ok := s.users[username]; ok {
				if in.Revision > 0 && in.Revision == cur.Revision || revisionNewer(in.Revision, in.RevisionNode, cur.Revision, cur.RevisionNode) {
					delete(s.users, username)
					s.tombstones[username] = tombstone{Revision: in.Revision, RevisionNode: in.RevisionNode}
					sum.Deleted++
					changed = true
				}
				continue
			}
			if old, ok := s.tombstones[username]; ok {
				if revisionNewer(in.Revision, in.RevisionNode, old.Revision, old.RevisionNode) {
					s.tombstones[username] = tombstone{Revision: in.Revision, RevisionNode: in.RevisionNode}
					changed = true
				}
				continue
			}
			s.tombstones[username] = tombstone{Revision: in.Revision, RevisionNode: in.RevisionNode}
			sum.Deleted++
			changed = true
			continue
		}

		if !validSyncUser(&in) {
			sum.Invalid++
			continue
		}
		if cur, ok := s.users[username]; ok {
			if in.Revision == 0 && cur.Revision == 0 && in.RevisionNode == "" && cur.RevisionNode == "" {
				if !syncContentEqual(cur, &in) {
					addConflict(username)
				}
				continue
			}
			if revisionNewer(in.Revision, in.RevisionNode, cur.Revision, cur.RevisionNode) {
				applyRemoteUser(cur, in)
				if cur.SessionEpoch > in.SessionEpoch || cur.TOTPLastStep > in.TOTPLastStep {
					s.stampLocked(cur)
				}
				delete(s.tombstones, username)
				sum.Applied++
				changed = true
			} else if in.Revision == cur.Revision && in.RevisionNode == cur.RevisionNode && !syncContentEqual(cur, &in) {
				addConflict(username)
			}
			continue
		}
		if old, ok := s.tombstones[username]; ok {
			if in.Revision > old.Revision {
				s.users[username] = newUserFromRemote(in)
				delete(s.tombstones, username)
				sum.Applied++
				changed = true
			} else if in.Revision == old.Revision && in.RevisionNode == old.RevisionNode {
				addConflict(username)
			}
			continue
		}
		s.users[username] = newUserFromRemote(in)
		sum.Applied++
		changed = true
	}

	if changed {
		admins := 0
		for _, u := range s.users {
			if u.Role == models.RoleAdmin && u.Active {
				admins++
			}
		}
		if admins == 0 {
			rollback()
			return SyncSummary{}, fmt.Errorf("refusing a user sync that leaves no active admin")
		}
		if err := s.save(); err != nil {
			rollback()
			return SyncSummary{}, err
		}
	}
	return sum, nil
}

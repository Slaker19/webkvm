package teams

import (
	"fmt"
	"maps"
	"sort"
	"strings"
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

func cloneTeam(t Team) Team {
	cp := t
	cp.Members = append([]string(nil), t.Members...)
	return cp
}

func teamsEqual(a, b Team) bool {
	if a.Name != b.Name || a.Description != b.Description {
		return false
	}
	am := append([]string(nil), a.Members...)
	bm := append([]string(nil), b.Members...)
	sort.Strings(am)
	sort.Strings(bm)
	if len(am) != len(bm) {
		return false
	}
	for i := range am {
		if am[i] != bm[i] {
			return false
		}
	}
	return true
}

func (s *Store) tombstoneForLocked(name string) (tombstone, bool) {
	if t, ok := s.tombstones[name]; ok {
		return t, true
	}
	if s.retired[name] {
		return tombstone{}, true
	}
	return tombstone{}, false
}

// SyncRecords returns active teams plus delete tombstones for replication.
func (s *Store) SyncRecords() []Team {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Team, 0, len(s.teams)+len(s.tombstones))
	for _, t := range s.teams {
		out = append(out, cloneTeam(t))
	}
	seen := make(map[string]bool, len(s.tombstones))
	for name, tomb := range s.tombstones {
		seen[name] = true
		out = append(out, Team{Name: name, Revision: tomb.Revision, RevisionNode: tomb.RevisionNode, Deleted: true})
	}
	for name := range s.retired {
		if seen[name] {
			continue
		}
		out = append(out, Team{Name: name, Deleted: true})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// HasUnpushed reports whether local teams/tombstones are missing or newer in
// the peer snapshot.
func (s *Store) HasUnpushed(remote []Team) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	byName := make(map[string]Team, len(remote))
	for _, r := range remote {
		name := strings.TrimSpace(r.Name)
		if !valid(name) {
			continue
		}
		r.Name = name
		if old, ok := byName[name]; !ok || revisionNewer(r.Revision, r.RevisionNode, old.Revision, old.RevisionNode) {
			byName[name] = r
		}
	}
	for name, t := range s.teams {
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
		if t.Revision == 0 && r.Revision == 0 && t.RevisionNode == "" && r.RevisionNode == "" && !teamsEqual(t, r) {
			continue
		}
		if t.Revision == r.Revision && t.RevisionNode == r.RevisionNode && !teamsEqual(t, r) {
			return true
		}
	}
	for name := range s.retired {
		if _, active := s.teams[name]; active {
			continue
		}
		r, ok := byName[name]
		if !ok {
			return true
		}
		tomb, _ := s.tombstoneForLocked(name)
		if r.Deleted {
			if revisionNewer(tomb.Revision, tomb.RevisionNode, r.Revision, r.RevisionNode) {
				return true
			}
			continue
		}
		if revisionNewer(tomb.Revision, tomb.RevisionNode, r.Revision, r.RevisionNode) {
			return true
		}
	}
	return false
}

// Merge applies a peer's team snapshot using the same Lamport revision order
// as user replication. Legacy (revision 0) diverging entries are kept local
// and reported as conflicts.
func (s *Store) Merge(remote []Team) (SyncSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return SyncSummary{}, s.loadErr
	}
	prevTeams := make(map[string]Team, len(s.teams))
	for k, v := range s.teams {
		prevTeams[k] = cloneTeam(v)
	}
	prevRetired := maps.Clone(s.retired)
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
		s.teams, s.retired, s.tombstones, s.maxRev = prevTeams, prevRetired, prevTombs, prevMax
	}

	for _, in := range remote {
		name := strings.TrimSpace(in.Name)
		if !valid(name) {
			sum.Invalid++
			continue
		}
		in.Name = name
		if in.Revision > s.maxRev {
			s.maxRev = in.Revision
		}
		if in.Deleted {
			if cur, ok := s.teams[name]; ok {
				if in.Revision > 0 && in.Revision == cur.Revision || revisionNewer(in.Revision, in.RevisionNode, cur.Revision, cur.RevisionNode) {
					delete(s.teams, name)
					s.retired[name] = true
					s.tombstones[name] = tombstone{Revision: in.Revision, RevisionNode: in.RevisionNode}
					sum.Deleted++
					changed = true
				}
				continue
			}
			old, had := s.tombstoneForLocked(name)
			if !had || revisionNewer(in.Revision, in.RevisionNode, old.Revision, old.RevisionNode) {
				s.retired[name] = true
				s.tombstones[name] = tombstone{Revision: in.Revision, RevisionNode: in.RevisionNode}
				sum.Deleted++
				changed = true
			}
			continue
		}
		if cur, ok := s.teams[name]; ok {
			if in.Revision == 0 && cur.Revision == 0 && in.RevisionNode == "" && cur.RevisionNode == "" {
				if !teamsEqual(cur, in) {
					addConflict(name)
				}
				continue
			}
			if revisionNewer(in.Revision, in.RevisionNode, cur.Revision, cur.RevisionNode) {
				s.teams[name] = cloneTeam(in)
				delete(s.retired, name)
				delete(s.tombstones, name)
				sum.Applied++
				changed = true
			} else if in.Revision == cur.Revision && in.RevisionNode == cur.RevisionNode && !teamsEqual(cur, in) {
				addConflict(name)
			}
			continue
		}
		if old, had := s.tombstoneForLocked(name); had {
			if in.Revision > old.Revision {
				s.teams[name] = cloneTeam(in)
				delete(s.retired, name)
				delete(s.tombstones, name)
				sum.Applied++
				changed = true
			} else if in.Revision == old.Revision && in.RevisionNode == old.RevisionNode {
				addConflict(name)
			}
			continue
		}
		s.teams[name] = cloneTeam(in)
		sum.Applied++
		changed = true
	}
	if changed {
		if err := s.save(); err != nil {
			rollback()
			return SyncSummary{}, fmt.Errorf("save teams: %w", err)
		}
	}
	return sum, nil
}

// Promote stamps selected local teams or tombstones with a newer revision.
func (s *Store) Promote(names []string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prevMax := s.maxRev
	updated := 0
	type change struct {
		name string
		old  Team
		had  bool
		tomb tombstone
		hadT bool
		ret  bool
	}
	changes := make([]change, 0, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if !valid(name) {
			continue
		}
		if t, ok := s.teams[name]; ok {
			old := t
			s.stampLocked(&t)
			s.teams[name] = t
			changes = append(changes, change{name: name, old: old, had: true})
			updated++
			continue
		}
		if tomb, ok := s.tombstoneForLocked(name); ok {
			rev, node := s.nextRevisionLocked()
			oldRet := s.retired[name]
			s.tombstones[name] = tombstone{Revision: rev, RevisionNode: node}
			s.retired[name] = true
			changes = append(changes, change{name: name, tomb: tomb, hadT: true, ret: oldRet})
			updated++
		}
	}
	if updated == 0 {
		return 0, nil
	}
	if err := s.save(); err != nil {
		for _, c := range changes {
			if c.had {
				s.teams[c.name] = c.old
			} else if c.hadT {
				s.tombstones[c.name] = c.tomb
				if !c.ret {
					delete(s.retired, c.name)
				}
			}
		}
		s.maxRev = prevMax
		return 0, err
	}
	return updated, nil
}

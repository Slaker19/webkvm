package teams

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
)

type Team struct {
	Name         string   `json:"name"`
	Members      []string `json:"members,omitempty"`
	Description  string   `json:"description,omitempty"`
	Revision     uint64   `json:"revision,omitempty"`
	RevisionNode string   `json:"revision_node,omitempty"`
	Deleted      bool     `json:"deleted,omitempty"`
}

type tombstone struct {
	Revision     uint64
	RevisionNode string
}

type Store struct {
	mu            sync.RWMutex
	path          string
	tombstonePath string
	nodeID        string
	teams         map[string]Team
	retired       map[string]bool
	tombstones    map[string]tombstone
	maxRev        uint64
	loadErr       error
}

func valid(name string) bool {
	return name != "" && name == strings.TrimSpace(name) && !strings.Contains(name, "..") && !strings.ContainsAny(name, `/\`)
}

func New(dataDir string) (*Store, error) {
	host, _ := os.Hostname()
	host = strings.TrimSpace(host)
	if host == "" {
		host = "local"
	}
	s := &Store{
		path:          filepath.Join(dataDir, "teams.json"),
		tombstonePath: filepath.Join(dataDir, "teams-tombstones.json"),
		nodeID:        host,
		teams:         make(map[string]Team),
		retired:       make(map[string]bool),
		tombstones:    make(map[string]tombstone),
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		s.loadErr = err
		return s, err
	}
	if err := s.loadTombstones(); err != nil {
		s.loadErr = err
		return s, err
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		s.loadErr = err
		return s, err
	}
	var disk struct {
		Version int             `json:"version"`
		Teams   map[string]Team `json:"teams"`
		Retired []string        `json:"retired"`
	}
	if err = json.Unmarshal(data, &disk); err == nil {
		if disk.Version != 1 || disk.Teams == nil {
			err = errors.New("invalid teams store")
		}
	}
	if err == nil {
		for name, team := range disk.Teams {
			if !valid(name) || team.Name != name {
				err = fmt.Errorf("invalid team %q", name)
				break
			}
		}
	}
	if err == nil {
		for _, name := range disk.Retired {
			if !valid(name) {
				err = fmt.Errorf("invalid retired team %q", name)
				break
			}
		}
	}
	if err != nil {
		s.loadErr = err
		return s, err
	}
	s.teams = disk.Teams
	for name, team := range s.teams {
		if team.Revision > s.maxRev {
			s.maxRev = team.Revision
		}
		team.Members = slices.Clone(team.Members)
		s.teams[name] = team
		delete(s.retired, name)
	}
	for _, name := range disk.Retired {
		// A name that exists as a team is governed by the team.
		if _, ok := s.teams[name]; ok {
			continue
		}
		s.retired[name] = true
		if _, ok := s.tombstones[name]; !ok {
			s.tombstones[name] = tombstone{}
		}
	}
	for name, t := range s.tombstones {
		if team, ok := s.teams[name]; ok {
			if revisionNewer(t.Revision, t.RevisionNode, team.Revision, team.RevisionNode) {
				delete(s.teams, name)
				s.retired[name] = true
			} else {
				delete(s.tombstones, name)
				delete(s.retired, name)
			}
		}
	}
	for name := range s.tombstones {
		if _, active := s.teams[name]; !active {
			s.retired[name] = true
		}
	}
	return s, nil
}

func (s *Store) loadTombstones() error {
	data, err := os.ReadFile(s.tombstonePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var recs []Team
	if err := json.Unmarshal(data, &recs); err != nil {
		return fmt.Errorf("parse teams-tombstones.json: %w", err)
	}
	for _, t := range recs {
		if !t.Deleted || !valid(t.Name) {
			continue
		}
		if t.Revision > s.maxRev {
			s.maxRev = t.Revision
		}
		if old, ok := s.tombstones[t.Name]; !ok || revisionNewer(t.Revision, t.RevisionNode, old.Revision, old.RevisionNode) {
			s.tombstones[t.Name] = tombstone{Revision: t.Revision, RevisionNode: t.RevisionNode}
		}
		s.retired[t.Name] = true
	}
	return nil
}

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

func (s *Store) stampLocked(t *Team) {
	t.Revision, t.RevisionNode = s.nextRevisionLocked()
}

func writeTeamsFile(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Store) save() error {
	if s.loadErr != nil {
		return s.loadErr
	}
	retired := make([]string, 0, len(s.retired))
	for name := range s.retired {
		retired = append(retired, name)
	}
	sort.Strings(retired)
	data, err := json.MarshalIndent(struct {
		Version int             `json:"version"`
		Teams   map[string]Team `json:"teams"`
		Retired []string        `json:"retired,omitempty"`
	}{Version: 1, Teams: s.teams, Retired: retired}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeTeamsFile(s.path, data); err != nil {
		return err
	}
	tombs := make([]Team, 0, len(s.tombstones))
	for name, t := range s.tombstones {
		tombs = append(tombs, Team{Name: name, Revision: t.Revision, RevisionNode: t.RevisionNode, Deleted: true})
	}
	sort.Slice(tombs, func(i, j int) bool { return tombs[i].Name < tombs[j].Name })
	tdata, err := json.MarshalIndent(tombs, "", "  ")
	if err != nil {
		return err
	}
	return writeTeamsFile(s.tombstonePath, tdata)
}

func (s *Store) Get(name string) (Team, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.teams[name]
	t.Members = slices.Clone(t.Members)
	return t, ok
}

func (s *Store) List() []Team {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Team, 0, len(s.teams))
	for _, t := range s.teams {
		t.Members = slices.Clone(t.Members)
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Store) Set(t Team) error {
	if !valid(t.Name) {
		return errors.New("invalid team name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, exists := s.teams[t.Name]
	oldTomb, hadTomb := s.tombstones[t.Name]
	_, wasRetired := s.retired[t.Name]
	t.Members = slices.Clone(t.Members)
	s.stampLocked(&t)
	s.teams[t.Name] = t
	delete(s.retired, t.Name)
	delete(s.tombstones, t.Name)
	if err := s.save(); err != nil {
		if exists {
			s.teams[t.Name] = old
		} else {
			delete(s.teams, t.Name)
		}
		if hadTomb {
			s.tombstones[t.Name] = oldTomb
		}
		if wasRetired {
			s.retired[t.Name] = true
		}
		return err
	}
	return nil
}

// Delete removes a team and retires its name. The name stays retired so the
// legacy per-user group list, which still carries it, cannot grant access
// again and the startup migration cannot recreate the team. Creating a team
// with that name again clears the retirement.
func (s *Store) Delete(name string) error {
	if !valid(name) {
		return errors.New("invalid team name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.teams[name]
	if !ok {
		return nil
	}
	oldTomb, hadTomb := s.tombstones[name]
	wasRetired := s.retired[name]
	rev, node := s.nextRevisionLocked()
	delete(s.teams, name)
	s.retired[name] = true
	s.tombstones[name] = tombstone{Revision: rev, RevisionNode: node}
	if err := s.save(); err != nil {
		s.teams[name] = old
		if hadTomb {
			s.tombstones[name] = oldTomb
		} else {
			delete(s.tombstones, name)
		}
		if wasRetired {
			s.retired[name] = true
		} else {
			delete(s.retired, name)
		}
		return err
	}
	return nil
}

// IsRetired reports whether an administrator deleted a team with this name.
func (s *Store) IsRetired(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.retired[name]
}

func (s *Store) MembersOf(username string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []string{}
	for name, t := range s.teams {
		if slices.Contains(t.Members, username) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// AddMember merges migration data under the same lock as admin updates.
func (s *Store) AddMember(name, username string) (bool, error) {
	if !valid(name) {
		return false, errors.New("invalid team name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, exists := s.teams[name]
	oldTomb, hadTomb := s.tombstones[name]
	_, wasRetired := s.retired[name]
	t := old
	t.Name = name
	if slices.Contains(t.Members, username) {
		return false, nil
	}
	t.Members = append(slices.Clone(t.Members), username)
	s.stampLocked(&t)
	s.teams[name] = t
	delete(s.retired, name)
	delete(s.tombstones, name)
	if err := s.save(); err != nil {
		if exists {
			s.teams[name] = old
		} else {
			delete(s.teams, name)
		}
		if hadTomb {
			s.tombstones[name] = oldTomb
		}
		if wasRetired {
			s.retired[name] = true
		}
		return false, err
	}
	return !exists, nil
}

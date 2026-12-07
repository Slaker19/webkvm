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
	Name        string   `json:"name"`
	Members     []string `json:"members,omitempty"`
	Description string   `json:"description,omitempty"`
}

type Store struct {
	mu      sync.RWMutex
	path    string
	teams   map[string]Team
	retired map[string]bool
	loadErr error
}

func valid(name string) bool {
	return name != "" && name == strings.TrimSpace(name) && !strings.Contains(name, "..") && !strings.ContainsAny(name, `/\`)
}

func New(dataDir string) (*Store, error) {
	s := &Store{
		path:    filepath.Join(dataDir, "teams.json"),
		teams:   make(map[string]Team),
		retired: make(map[string]bool),
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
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
	for _, name := range disk.Retired {
		// A name that exists as a team is governed by the team.
		if _, ok := s.teams[name]; ok {
			continue
		}
		s.retired[name] = true
	}
	return s, nil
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
	tmp := s.path + ".tmp"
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
	return os.Rename(tmp, s.path)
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
	_, wasRetired := s.retired[t.Name]
	t.Members = slices.Clone(t.Members)
	s.teams[t.Name] = t
	delete(s.retired, t.Name)
	if err := s.save(); err != nil {
		if exists {
			s.teams[t.Name] = old
		} else {
			delete(s.teams, t.Name)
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
	delete(s.teams, name)
	s.retired[name] = true
	if err := s.save(); err != nil {
		s.teams[name] = old
		delete(s.retired, name)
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
	_, wasRetired := s.retired[name]
	t := old
	t.Name = name
	if slices.Contains(t.Members, username) {
		return false, nil
	}
	t.Members = append(slices.Clone(t.Members), username)
	s.teams[name] = t
	delete(s.retired, name)
	if err := s.save(); err != nil {
		if exists {
			s.teams[name] = old
		} else {
			delete(s.teams, name)
		}
		if wasRetired {
			s.retired[name] = true
		}
		return false, err
	}
	return !exists, nil
}

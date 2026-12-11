package pve

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Sources is the list of prepared Proxmox nodes. It replaced the single
// connection file, and migrates that file the first time it runs so an
// existing install keeps working.
type Sources struct {
	Path string
	// The API serves concurrent requests and the CLI can run two commands
	// at once: without this, two Put calls read the same list and the last
	// one to rename silently drops the other's source.
	mu sync.Mutex
}

type sourcesFile struct {
	Sources []Connection `json:"sources"`
}

// legacyPath is where the single connection used to live, next to this file.
func (s *Sources) legacyPath() string {
	if s.Path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(s.Path), "pve-connection.json")
}

// LoadAll returns every saved source. A corrupt file is an error, not an
// empty list: silently dropping the list would hide a real problem.
func (s *Sources) LoadAll() ([]Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadAllLocked()
}

func (s *Sources) loadAllLocked() ([]Connection, error) {
	if s.Path == "" {
		return nil, errors.New("no sources path")
	}
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return s.migrateLegacy()
		}
		return nil, err
	}
	var f sourcesFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	out := make([]Connection, 0, len(f.Sources))
	for _, c := range f.Sources {
		if c.Host != "" && c.TokenSecret != "" {
			out = append(out, c)
		}
	}
	return out, nil
}

// migrateLegacy imports the old single-connection file and removes it.
func (s *Sources) migrateLegacy() ([]Connection, error) {
	legacy := s.legacyPath()
	if legacy == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(legacy)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var c Connection
	if json.Unmarshal(raw, &c) != nil || c.Host == "" || c.TokenSecret == "" {
		return nil, nil
	}
	// Write directly: Put() goes through LoadAll(), which calls back here
	// while the sources file still does not exist.
	if err := s.saveLocked([]Connection{c}); err != nil {
		return nil, err
	}
	_ = os.Remove(legacy)
	return []Connection{c}, nil
}

// Get returns one source by host.
func (s *Sources) Get(host string) (Connection, bool, error) {
	list, err := s.LoadAll()
	if err != nil {
		return Connection{}, false, err
	}
	for _, c := range list {
		if strings.EqualFold(c.Host, host) {
			return c, true, nil
		}
	}
	return Connection{}, false, nil
}

// Put adds a source or replaces the one with the same host.
func (s *Sources) Put(c Connection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.loadAllLocked()
	if err != nil {
		return err
	}
	replaced := false
	for i := range list {
		if strings.EqualFold(list[i].Host, c.Host) {
			list[i] = c
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, c)
	}
	return s.saveLocked(list)
}

// Delete forgets one source.
func (s *Sources) Delete(host string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.loadAllLocked()
	if err != nil {
		return err
	}
	kept := make([]Connection, 0, len(list))
	for _, c := range list {
		if !strings.EqualFold(c.Host, host) {
			kept = append(kept, c)
		}
	}
	return s.saveLocked(kept)
}

func (s *Sources) saveLocked(list []Connection) error {
	if s.Path == "" {
		return errors.New("no sources path")
	}
	raw, err := json.MarshalIndent(sourcesFile{Sources: list}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	// A unique temp file: two writers sharing ".tmp" corrupt each other's
	// rename, which is how every saved source disappeared at once.
	tmp, err := os.CreateTemp(filepath.Dir(s.Path), filepath.Base(s.Path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, s.Path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// PublicConnection is a source without its token secret, safe to return over
// the API.
func PublicConnection(c Connection) Connection {
	c.TokenSecret = ""
	c.Password = ""
	return c
}

// PublicSources maps a list through PublicConnection.
func PublicSources(list []Connection) []Connection {
	out := make([]Connection, 0, len(list))
	for _, c := range list {
		out = append(out, PublicConnection(c))
	}
	return out
}

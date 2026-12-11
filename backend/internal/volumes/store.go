package volumes

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"webkvm/internal/models"
)

type Owner struct {
	Owner     string    `json:"owner,omitempty"`
	Groups    []string  `json:"groups,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Capacity is the volume size in bytes, recorded when WebKVM creates
	// or uploads it. Quota accounting uses it so a standalone volume counts
	// without an extra libvirt call per check. Zero means unknown.
	Capacity int64 `json:"capacity,omitempty"`
}

type Store struct {
	mu   sync.RWMutex
	path string
	vols map[string]Owner
}

func valid(s string) bool {
	return s != "" && !strings.Contains(s, "..") && !strings.ContainsAny(s, `/\`)
}

func New(dataDir string) (*Store, error) {
	s := &Store{path: filepath.Join(dataDir, "volumes.json"), vols: make(map[string]Owner)}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return s, err
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	var disk struct {
		Version int              `json:"version"`
		Volumes map[string]Owner `json:"volumes"`
	}
	if err := json.Unmarshal(data, &disk); err != nil {
		return s, err
	}
	if disk.Version != 1 || disk.Volumes == nil {
		return s, errors.New("invalid volumes store")
	}
	for key := range disk.Volumes {
		parts := strings.Split(key, "/")
		if len(parts) != 2 || !valid(parts[0]) || !valid(parts[1]) {
			return s, fmt.Errorf("invalid volume key %q", key)
		}
	}
	s.vols = disk.Volumes
	return s, nil
}

func (s *Store) save() error {
	data, err := json.MarshalIndent(struct {
		Version int              `json:"version"`
		Volumes map[string]Owner `json:"volumes"`
	}{1, s.vols}, "", "  ")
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

func (s *Store) Get(pool, name string) (Owner, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	o, ok := s.vols[pool+"/"+name]
	o.Groups = append([]string(nil), o.Groups...)
	return o, ok
}

func (s *Store) Set(pool, name string, o Owner) error {
	return s.set(pool, name, o, true)
}

// SetIfAbsent registers a new volume without replacing existing ownership.
// A conflicting record returns an error matching os.ErrExist.
func (s *Store) SetIfAbsent(pool, name string, o Owner) error {
	return s.set(pool, name, o, false)
}

func (s *Store) set(pool, name string, o Owner, replace bool) error {
	if !valid(pool) || !valid(name) {
		return errors.New("invalid volume name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := pool + "/" + name
	old, exists := s.vols[key]
	if exists && !replace {
		return os.ErrExist
	}
	o.Groups = append([]string(nil), o.Groups...)
	s.vols[key] = o
	if err := s.save(); err != nil {
		if exists {
			s.vols[key] = old
		} else {
			delete(s.vols, key)
		}
		return err
	}
	return nil
}

// Relocate transfers the complete registration for each disk in one save.
// An unregistered source clears any stale destination registration.
func (s *Store) Relocate(disks []models.VolumeRelocation) error {
	for _, d := range disks {
		if !valid(d.DestPool) || !valid(d.DestName) ||
			(d.SourcePool != "" && (!valid(d.SourcePool) || !valid(d.SourceName))) {
			return errors.New("invalid volume name")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.vols
	next := maps.Clone(previous)
	for _, d := range disks {
		if d.SourcePool != "" {
			delete(next, d.SourcePool+"/"+d.SourceName)
		}
	}
	for _, d := range disks {
		dest := d.DestPool + "/" + d.DestName
		if o, ok := previous[d.SourcePool+"/"+d.SourceName]; ok {
			next[dest] = o
		} else {
			delete(next, dest)
		}
	}
	s.vols = next
	if err := s.save(); err != nil {
		s.vols = previous
		return err
	}
	return nil
}

// PublishNew rejects an existing ownership record and publishes a new volume
// before recording its owner. Readers cannot observe an old ACL for the new
// file. publish must atomically refuse to replace an existing destination;
// the caller must roll back its publication if saving the record fails.
func (s *Store) PublishNew(pool, name string, o Owner, publish func() error) error {
	if !valid(pool) || !valid(name) {
		return errors.New("invalid volume name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := pool + "/" + name
	if _, exists := s.vols[key]; exists {
		return fmt.Errorf("volume ownership already registered for %q: %w", key, os.ErrExist)
	}
	if err := publish(); err != nil {
		return err
	}
	o.Groups = append([]string(nil), o.Groups...)
	s.vols[key] = o
	if err := s.save(); err != nil {
		delete(s.vols, key)
		return err
	}
	return nil
}

func (s *Store) Delete(pool, name string) error {
	if !valid(pool) || !valid(name) {
		return errors.New("invalid volume name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := pool + "/" + name
	old, ok := s.vols[key]
	if !ok {
		return nil
	}
	delete(s.vols, key)
	if err := s.save(); err != nil {
		s.vols[key] = old
		return err
	}
	return nil
}

func (s *Store) List() map[string]Owner {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]Owner, len(s.vols))
	for k, v := range s.vols {
		v.Groups = append([]string(nil), v.Groups...)
		out[k] = v
	}
	return out
}

func (s *Store) Names() []string {
	list := s.List()
	names := make([]string, 0, len(list))
	for k := range list {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

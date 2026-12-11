package backupstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
)

func (s *Store) runScopesPath() string {
	return filepath.Join(s.dataDir, "run-scopes.json")
}

// Load the catalog independently of the display history. Only migrate once,
// before the restart sweep or later jobs can evict recoverable scope records.
func (s *Store) loadRunScopes() error {
	s.runScopes = make(map[string]map[string]string)
	data, err := os.ReadFile(s.runScopesPath())
	if err == nil {
		if err := json.Unmarshal(data, &s.runScopes); err != nil || s.runScopes == nil {
			return fmt.Errorf("invalid backup run scope catalog %s", s.runScopesPath())
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	for _, j := range s.jobs {
		// A scoped job has explicit authority. For fleet scope require a
		// terminal stage set by the backup runner; restore and reconcile
		// jobs also reference archives but cannot attest their scope.
		if j.ScopeVMID == "" && ((j.Mode != "full" && j.Mode != "incremental") ||
			(j.Stage != "done" && j.Stage != "failed")) {
			continue
		}
		add := func(filename string) {
			suffix := runSuffixFromFilename(filename)
			if suffix == "" {
				return
			}
			scopes := s.runScopes[j.TargetID]
			if scopes == nil {
				scopes = make(map[string]string)
				s.runScopes[j.TargetID] = scopes
			}
			if prior, known := scopes[suffix]; known && prior != j.ScopeVMID {
				// A conflicting legacy record cannot authorize pruning.
				scopes[suffix] = "\x00"
			} else {
				scopes[suffix] = j.ScopeVMID
			}
		}
		add(j.Filename)
		for _, filename := range j.Filenames {
			add(filename)
		}
		for _, file := range j.Files {
			add(file.Filename)
		}
	}
	for _, scopes := range s.runScopes {
		for suffix, scope := range scopes {
			if scope == "\x00" {
				delete(scopes, suffix)
			}
		}
	}
	return saveJSON(s.runScopesPath(), s.runScopes)
}

func (s *Store) targetRunScopes(targetID string) map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return maps.Clone(s.runScopes[targetID])
}

// Record the scope before writing any archive, including remote staging.
func (s *Store) recordRunScope(targetID, suffix, vmID string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.runScopes[targetID]
	scopes := make(map[string]string, len(before)+1)
	maps.Copy(scopes, before)
	if _, exists := scopes[suffix]; exists {
		return fmt.Errorf("backup run scope already exists for %s", suffix)
	}
	scopes[suffix] = vmID
	return s.saveTargetRunScopes(targetID, before, scopes)
}

// Forget only after a successful whole-run deletion. Missing files in a
// listing or a partial deletion are insufficient evidence to drop scope.
func (s *Store) forgetRunScopes(targetID string, suffixes []string) error {
	if len(suffixes) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.runScopes[targetID]
	scopes := maps.Clone(before)
	for _, suffix := range suffixes {
		delete(scopes, suffix)
	}
	if len(scopes) == len(before) {
		return nil
	}
	return s.saveTargetRunScopes(targetID, before, scopes)
}

// Caller holds s.mu.
func (s *Store) saveTargetRunScopes(targetID string, before, after map[string]string) error {
	if len(after) == 0 {
		delete(s.runScopes, targetID)
	} else {
		s.runScopes[targetID] = after
	}
	if err := saveJSON(s.runScopesPath(), s.runScopes); err != nil {
		if before == nil {
			delete(s.runScopes, targetID)
		} else {
			s.runScopes[targetID] = before
		}
		return fmt.Errorf("save backup run scopes: %w", err)
	}
	return nil
}

package backupstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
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
	if len(scopes) != len(before) {
		if err := s.saveTargetRunScopes(targetID, before, scopes); err != nil {
			return err
		}
	}
	var cleanupErr error
	for _, suffix := range suffixes {
		index, err := s.remoteRunPath(targetID, suffix)
		if err == nil {
			err = os.Remove(index)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove remote backup index: %w", err))
		}
	}
	return cleanupErr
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

type remoteRunIndex struct {
	Files    []string `json:"files"`
	Complete bool     `json:"complete"`
}

func (s *Store) remoteRunPath(targetID, suffix string) (string, error) {
	name := suffix + ".json"
	if !filepath.IsLocal(targetID) || filepath.Base(targetID) != targetID ||
		!filepath.IsLocal(name) || !isRunSuffix(suffix) {
		return "", fmt.Errorf("invalid backup target or run suffix: %q, %q", targetID, suffix)
	}
	return filepath.Join(s.dataDir, "remote-runs", targetID, name), nil
}

// Keep the write-time inventory independent of history eviction and reconciliation.
func (s *Store) recordRemoteRun(targetID, suffix string, files []JobFile, complete bool) error {
	p, err := s.remoteRunPath(targetID, suffix)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return fmt.Errorf("create remote backup index directory: %w", err)
	}
	index := remoteRunIndex{Complete: complete, Files: make([]string, 0, len(files))}
	for _, f := range files {
		index.Files = append(index.Files, f.Filename)
	}
	if err := saveJSON(p, index); err != nil {
		return fmt.Errorf("save remote backup index: %w", err)
	}
	return nil
}

func (s *Store) expectedRestoreFiles(tgt Target, suffix string) (remoteRunIndex, error) {
	if tgt.Type == TargetS3 || tgt.Type == TargetSFTP {
		p, err := s.remoteRunPath(tgt.ID, suffix)
		if err != nil {
			return remoteRunIndex{}, err
		}
		data, err := os.ReadFile(p)
		if err == nil {
			var index remoteRunIndex
			if err := json.Unmarshal(data, &index); err != nil || len(index.Files) == 0 {
				return remoteRunIndex{}, fmt.Errorf("invalid remote backup index for run %q", suffix)
			}
			return index, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return remoteRunIndex{}, fmt.Errorf("read remote backup index: %w", err)
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	index := remoteRunIndex{Complete: true}
	expected := make(map[string]bool)
	for _, j := range s.jobs {
		if j.TargetID != tgt.ID || !hasRunInventory(j) {
			continue
		}
		matches := j.RunSuffix == suffix
		add := func(name string) {
			if runSuffixFromFilename(name) == suffix {
				expected[name] = true
				matches = true
			}
		}
		for _, f := range j.Files {
			add(f.Filename)
		}
		for _, name := range j.Filenames {
			add(name)
		}
		add(j.Filename)
		if matches && j.Status != "success" {
			index.Complete = false
		}
	}
	for name := range expected {
		index.Files = append(index.Files, name)
	}
	sort.Strings(index.Files)
	return index, nil
}

func hasRunInventory(j *Job) bool {
	return j.Mode == "full" || (j.Mode == "" && (j.RunSuffix != "" || len(j.Files) > 0 || len(j.Filenames) > 0))
}

// Package storage keeps a bounded, atomically persisted observation window.
package storage

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/allenqi666888/shishice-probe/internal/probe"
)

type Store struct {
	mu      sync.RWMutex
	path    string
	limit   int
	results []probe.Result
}

func Open(path string, limit int) (*Store, error) {
	if limit < 1 {
		return nil, fmt.Errorf("retention must be positive")
	}
	s := &Store{path: path, limit: limit, results: []probe.Result{}}
	if path == "" {
		return s, nil
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > 64<<20 {
		return nil, fmt.Errorf("state file exceeds 64 MiB")
	}
	d := json.NewDecoder(f)
	if err := d.Decode(&s.results); err != nil {
		return nil, fmt.Errorf("read state (refusing to overwrite corrupt data): %w", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("state contains trailing data")
	}
	if len(s.results) > limit {
		s.results = s.results[len(s.results)-limit:]
	}
	return s, nil
}

func (s *Store) List() []probe.Result {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]probe.Result{}, s.results...)
}

// Add deduplicates by (node, id), persists before acknowledging, and reports
// dropped oldest entries when the configured retention/spool limit is exceeded.
func (s *Store) Add(batch []probe.Result) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := make(map[string]bool, len(s.results))
	for _, r := range s.results {
		seen[r.Node+"/"+r.ID] = true
	}
	next := append([]probe.Result{}, s.results...)
	for _, r := range batch {
		key := r.Node + "/" + r.ID
		if !seen[key] {
			next = append(next, r)
			seen[key] = true
		}
	}
	if len(next) == len(s.results) {
		return 0, nil
	}
	dropped := 0
	if len(next) > s.limit {
		dropped = len(next) - s.limit
		next = next[dropped:]
	}
	if err := s.save(next); err != nil {
		return 0, err
	}
	s.results = next
	return dropped, nil
}

func (s *Store) Remove(batch []probe.Result) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make(map[string]bool, len(batch))
	for _, r := range batch {
		ids[r.Node+"/"+r.ID] = true
	}
	next := make([]probe.Result, 0, len(s.results))
	for _, r := range s.results {
		if !ids[r.Node+"/"+r.ID] {
			next = append(next, r)
		}
	}
	if err := s.save(next); err != nil {
		return err
	}
	s.results = next
	return nil
}

func (s *Store) save(results []probe.Result) error {
	if s.path == "" {
		return nil
	}
	body, err := json.Marshal(results)
	if err != nil {
		return err
	}
	if len(body) > 64<<20 {
		return fmt.Errorf("state exceeds 64 MiB; reduce retention or result size")
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".probe-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(body); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.path)
}

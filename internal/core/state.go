package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// State is the link state, stored locally in <root>/.linkdex/state.json.
type State struct {
	Version int      `json:"version"`
	Records []Record `json:"records"`
}

func statePath(root string) string { return filepath.Join(root, stateDir, "state.json") }

// LoadState reads the state; a missing file yields an empty state.
func LoadState(root string) (*State, error) {
	st := &State{Version: 1}
	b, err := os.ReadFile(statePath(root))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, err
	}
	return st, nil
}

// Save writes the state; an empty state removes the .linkdex directory.
func (s *State) Save(root string) error {
	if len(s.Records) == 0 {
		return os.RemoveAll(filepath.Join(root, stateDir))
	}
	if err := os.MkdirAll(filepath.Join(root, stateDir), 0o755); err != nil {
		return err
	}
	// keep the state directory out of version control
	_ = os.WriteFile(filepath.Join(root, stateDir, ".gitignore"), []byte("*\n"), 0o644)
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(statePath(root), append(b, '\n'), 0o644)
}

// Find returns the record for key, or nil.
func (s *State) Find(key string) *Record {
	for i := range s.Records {
		if s.Records[i].Key == key {
			return &s.Records[i]
		}
	}
	return nil
}

// Put inserts or replaces a record.
func (s *State) Put(r Record) {
	for i := range s.Records {
		if s.Records[i].Key == r.Key {
			s.Records[i] = r
			return
		}
	}
	s.Records = append(s.Records, r)
}

// Remove deletes the record with key.
func (s *State) Remove(key string) {
	out := s.Records[:0]
	for _, r := range s.Records {
		if r.Key != key {
			out = append(out, r)
		}
	}
	s.Records = out
}

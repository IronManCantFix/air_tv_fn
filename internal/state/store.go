package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// DesiredState represents the persisted user intent for the capture pipeline.
type DesiredState string

const (
	DesiredRunning DesiredState = "running"
	DesiredStopped DesiredState = "stopped"
)

type stateFile struct {
	DesiredState DesiredState `json:"desired_state"`
}

// Store persists DesiredState in a JSON file using atomic rename semantics.
type Store struct {
	mu   sync.Mutex
	path string
}

// NewStore creates a Store backed by path (typically $TRIM_PKGVAR/state.json).
func NewStore(path string) *Store {
	return &Store{path: path}
}

// Load returns the persisted desired state, defaulting to DesiredRunning when
// the state file does not exist yet (first install).
func (s *Store) Load() (DesiredState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DesiredRunning, nil
		}
		return "", fmt.Errorf("read state %s: %w", s.path, err)
	}

	var sf stateFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sf); err != nil {
		return "", fmt.Errorf("parse state %s: %w", s.path, err)
	}
	if !isValidState(sf.DesiredState) {
		return "", fmt.Errorf("invalid desired_state %q", sf.DesiredState)
	}
	return sf.DesiredState, nil
}

// Set validates and atomically persists desired with mode 0600.
func (s *Store) Set(desired DesiredState) error {
	if !isValidState(desired) {
		return fmt.Errorf("invalid desired_state %q: must be %q or %q", desired, DesiredRunning, DesiredStopped)
	}

	data, err := json.Marshal(stateFile{DesiredState: desired})
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}
	data = append(data, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()

	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp state: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp state: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("rename temp state to %s: %w", s.path, err)
	}
	cleanup = false
	return nil
}

func isValidState(st DesiredState) bool {
	return st == DesiredRunning || st == DesiredStopped
}

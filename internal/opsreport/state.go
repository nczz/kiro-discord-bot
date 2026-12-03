package opsreport

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const stateVersion = 1

type PendingDelivery struct {
	Slot          time.Time `json:"slot"`
	EventID       string    `json:"event_id"`
	Attempts      int       `json:"attempts"`
	NextAttemptAt time.Time `json:"next_attempt_at"`
}

type State struct {
	Version       int              `json:"version"`
	Initialized   bool             `json:"initialized"`
	LastSlot      time.Time        `json:"last_slot,omitempty"`
	Pending       *PendingDelivery `json:"pending,omitempty"`
	LastSuccessAt time.Time        `json:"last_success_at,omitempty"`
	LastAttemptAt time.Time        `json:"last_attempt_at,omitempty"`
	LastErrorCode string           `json:"last_error_code,omitempty"`
}

type StateStore struct {
	mu    sync.Mutex
	path  string
	state State
}

func OpenStateStore(dataDir string) (*StateStore, error) {
	if dataDir == "" {
		return nil, errors.New("data directory is required")
	}
	dir := filepath.Join(dataDir, "ops-report")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	store := &StateStore{path: filepath.Join(dir, "state.json"), state: State{Version: stateVersion}}
	data, err := os.ReadFile(store.path)
	if err != nil {
		if os.IsNotExist(err) {
			return store, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, &store.state); err != nil {
		return nil, err
	}
	if store.state.Version != stateVersion {
		return nil, errors.New("unsupported ops report state version")
	}
	return store, nil
}

func (s *StateStore) Read() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneState(s.state)
}

func (s *StateStore) Save(state State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state.Version = stateVersion
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	s.state = cloneState(state)
	return nil
}

func cloneState(state State) State {
	if state.Pending != nil {
		pending := *state.Pending
		state.Pending = &pending
	}
	return state
}

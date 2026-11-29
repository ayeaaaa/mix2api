package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/secrets"
)

const maxLastDeliveries = 50

// DeliveryRecord is one channel attempt shown by the status endpoint. The
// bounded list lives in memory only; the persisted state file holds dedupe
// timestamps and summary period markers.
type DeliveryRecord struct {
	At       time.Time `json:"at"`
	Event    string    `json:"event"`
	Title    string    `json:"title,omitempty"`
	Severity string    `json:"severity,omitempty"`
	Channel  string    `json:"channel"`
	OK       bool      `json:"ok"`
	Error    string    `json:"error,omitempty"`
}

type persistedState struct {
	LastSent  map[string]int64  `json:"last_sent,omitempty"`
	Summaries map[string]string `json:"summaries,omitempty"`
}

func newPersistedState() persistedState {
	return persistedState{
		LastSent:  map[string]int64{},
		Summaries: map[string]string{},
	}
}

func loadState(path string) (persistedState, error) {
	state := newPersistedState()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, nil
		}
		return state, fmt.Errorf("notify: read state: %w", err)
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return newPersistedState(), fmt.Errorf("notify: decode state: %w", err)
	}
	if state.LastSent == nil {
		state.LastSent = map[string]int64{}
	}
	if state.Summaries == nil {
		state.Summaries = map[string]string{}
	}
	return state, nil
}

func saveState(path string, state persistedState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("notify: encode state: %w", err)
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("notify: create state directory: %w", err)
	}
	if err := secrets.WritePrivate(path, data); err != nil {
		return fmt.Errorf("notify: write state: %w", err)
	}
	return nil
}

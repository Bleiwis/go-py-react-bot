package execution

import (
	"encoding/json"
	"os"
	"sync"
)

var persistenceMu sync.Mutex

// GlobalConfig holds system-wide settings.
type GlobalConfig struct {
	IsSimulated bool `json:"isSimulated"`
	IsStopped   bool `json:"isStopped"`
}

// BotSavedState holds the persisted state for a single bot.
type BotSavedState struct {
	Symbol          string                `json:"symbol"`
	Capital         float64               `json:"capital"`
	WallSensitivity float64               `json:"wallSensitivity"`
	StdThreshold    float64               `json:"stdThreshold"`
	RiskThreshold   float64               `json:"riskThreshold"`
	IsActive        bool                  `json:"isActive"`
	ActiveTrails    map[string]TrailState  `json:"activeTrails"`
}

// SavedState defines the structure for persisting multi-bot Go backend context.
type SavedState struct {
	GlobalConfig GlobalConfig               `json:"globalConfig"`
	Bots         map[string]BotSavedState   `json:"bots"`
}

// SaveBackendState serializes and saves the state to a JSON file.
func SaveBackendState(filePath string, state *SavedState) error {
	persistenceMu.Lock()
	defer persistenceMu.Unlock()

	bytes, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filePath, bytes, 0644)
}

// LoadBackendState reads and deserializes the state from a JSON file.
// It handles both the old single-bot format and the new multi-bot format.
func LoadBackendState(filePath string) (*SavedState, error) {
	persistenceMu.Lock()
	defer persistenceMu.Unlock()

	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		return nil, nil
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}

	// Try new multi-bot format first
	var state SavedState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}

	// If Bots map is populated, it's the new format
	if len(state.Bots) > 0 {
		return &state, nil
	}

	// Attempt migration from legacy single-bot format
	var legacy legacySavedState
	if err := json.Unmarshal(data, &legacy); err != nil {
		return &state, nil // Return the (empty) new format if legacy parse fails
	}

	// Migrate legacy to new format
	if legacy.Symbol != "" {
		migrated := &SavedState{
			GlobalConfig: GlobalConfig{
				IsSimulated: legacy.IsSimulated,
				IsStopped:   legacy.IsStopped,
			},
			Bots: map[string]BotSavedState{
				legacy.Symbol: {
					Symbol:          legacy.Symbol,
					Capital:         legacy.Capital,
					WallSensitivity: legacy.WallSensitivity,
					StdThreshold:    legacy.StdThreshold,
					RiskThreshold:   legacy.RiskThreshold,
					IsActive:        true,
					ActiveTrails:    legacy.ActiveTrails,
				},
			},
		}
		return migrated, nil
	}

	return &state, nil
}

// legacySavedState is the old single-bot state format for migration.
type legacySavedState struct {
	IsSimulated     bool                  `json:"isSimulated"`
	IsStopped       bool                  `json:"isStopped"`
	RiskThreshold   float64               `json:"riskThreshold"`
	Symbol          string                `json:"symbol"`
	Capital         float64               `json:"capital"`
	WallSensitivity float64               `json:"wallSensitivity"`
	StdThreshold    float64               `json:"stdThreshold"`
	ActiveTrails    map[string]TrailState  `json:"activeTrails"`
}

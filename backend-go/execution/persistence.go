package execution

import (
	"encoding/json"
	"os"
)

// SavedState defines the structure for persisting Go backend context.
type SavedState struct {
	IsSimulated   bool                  `json:"isSimulated"`
	IsStopped     bool                  `json:"isStopped"`
	RiskThreshold float64               `json:"riskThreshold"`
	Symbol        string                `json:"symbol"`
	Capital       float64               `json:"capital"`
	ActiveTrails  map[string]TrailState `json:"activeTrails"`
}

// SaveBackendState serializes and saves the state to a JSON file.
func SaveBackendState(filePath string, state *SavedState) error {
	bytes, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filePath, bytes, 0644)
}

// LoadBackendState reads and deserializes the state from a JSON file.
func LoadBackendState(filePath string) (*SavedState, error) {
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		return nil, nil
	}
	bytes, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	var state SavedState
	if err := json.Unmarshal(bytes, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

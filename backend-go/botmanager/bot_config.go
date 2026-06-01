package botmanager

// BotConfig holds the per-bot configuration parameters.
type BotConfig struct {
	Capital         float64 `json:"capital"`
	WallSensitivity float64 `json:"wallSensitivity"`
	StdThreshold    float64 `json:"stdThreshold"`
	RiskThreshold   float64 `json:"riskThreshold"`
	IsActive        bool    `json:"isActive"` // Is this bot actively trading?
}

// DefaultBotConfig returns sensible defaults for a new bot.
func DefaultBotConfig() BotConfig {
	return BotConfig{
		Capital:         100.0,
		WallSensitivity: 0.20,
		StdThreshold:    2.5,
		RiskThreshold:   2.5,
		IsActive:        false, // Start in monitoring-only mode by default
	}
}

// BotSummary is a lightweight view returned to the frontend.
type BotSummary struct {
	Symbol      string  `json:"symbol"`
	IsActive    bool    `json:"isActive"`
	HasPosition bool    `json:"hasPosition"`
	Capital     float64 `json:"capital"`
}

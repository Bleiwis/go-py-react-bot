package botmanager

import (
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"

	"github.com/lewisbernal/trading-bot/backend-go/exchange"
	"github.com/lewisbernal/trading-bot/backend-go/execution"
	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

// BotInstance represents a single symbol's trading pipeline.
type BotInstance struct {
	Symbol      string
	Book        *lob.OrderBook
	Connector   *exchange.BybitConnector
	TrailingMgr *execution.TrailingManager
	Config      BotConfig
	Cmd         *exec.Cmd
	Shm         *lob.ShmWriter
	mu          sync.RWMutex
}

// BotTelemetry holds the per-bot telemetry snapshot for WebSocket broadcast.
type BotTelemetry struct {
	Bids            [][2]float64           `json:"bids"`
	Asks            [][2]float64           `json:"asks"`
	Symbol          string                 `json:"symbol"`
	IsActive        bool                   `json:"isActive"`
	HasPosition     bool                   `json:"hasPosition"`
	PositionSide    string                 `json:"positionSide"`
	PositionEntry   float64                `json:"positionEntry"`
	PositionQty     float64                `json:"positionQty"`
	TPPrice         float64                `json:"tpPrice"`
	PeakPrice       float64                `json:"peakPrice"`
	Capital         float64                `json:"capital"`
	WallSensitivity float64                `json:"wallSensitivity"`
	StdThreshold    float64                `json:"stdThreshold"`
	RiskThreshold   float64                `json:"riskThreshold"`
	SupportWall     float64                `json:"supportWall"`
	ResistanceWall  float64                `json:"resistanceWall"`
	Orders          []*execution.OpenOrder `json:"orders"`
}

// BotManager orchestrates multiple BotInstance pipelines.
type BotManager struct {
	bots          map[string]*BotInstance
	mu            sync.RWMutex
	client        *exchange.BybitClient
	useTestnet    bool
	OnStateChange func() // called when bot list or config changes
}

var (
	telemetryDepthOnce  sync.Once
	telemetryDepthValue int
)

func getTelemetryDepth() int {
	telemetryDepthOnce.Do(func() {
		telemetryDepthValue = 50
		if raw := os.Getenv("TELEMETRY_DEPTH"); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
				telemetryDepthValue = parsed
			}
		}
	})
	return telemetryDepthValue
}

// NewBotManager creates a new BotManager.
func NewBotManager(client *exchange.BybitClient, useTestnet bool) *BotManager {
	return &BotManager{
		bots:       make(map[string]*BotInstance),
		client:     client,
		useTestnet: useTestnet,
	}
}

// AddBot creates and starts a new bot pipeline for the given symbol.
func (bm *BotManager) AddBot(symbol string, config BotConfig) error {
	bm.mu.Lock()
	defer bm.mu.Unlock()

	if _, exists := bm.bots[symbol]; exists {
		return fmt.Errorf("bot for symbol %s already exists", symbol)
	}

	book := lob.NewOrderBook(symbol)
	bm.client.RegisterBook(symbol, book)
	go bm.client.FetchSymbolPrecision(symbol)
	connector := exchange.NewBybitConnector(symbol, book, bm.useTestnet)
	trailingMgr := execution.NewTrailingManager(bm.client, book)

	// Wire trailing state changes to parent
	trailingMgr.OnStateChange = func() {
		if bm.OnStateChange != nil {
			bm.OnStateChange()
		}
	}

	trailingMgr.Start()
	go connector.Start()

	shm, err := lob.NewShmWriter(symbol)
	if err != nil {
		log.Printf("[BotManager] Failed to create ShmWriter for %s: %v", symbol, err)
	}

	bot := &BotInstance{
		Symbol:      symbol,
		Book:        book,
		Connector:   connector,
		TrailingMgr: trailingMgr,
		Config:      config,
		Shm:         shm,
	}

	bm.bots[symbol] = bot
	log.Printf("[BotManager] Added bot for %s (active=%t, capital=%.2f)", symbol, config.IsActive, config.Capital)

	// Clean up stale Python state file if Go has no active trail for this symbol on startup
	hasActiveTrail := false
	for _, trail := range trailingMgr.GetActiveTrails() {
		if trail.Symbol == symbol {
			hasActiveTrail = true
			break
		}
	}
	if !hasActiveTrail {
		stateFile := fmt.Sprintf("python-state-%s.json", symbol)
		if err := os.Remove(stateFile); err == nil {
			log.Printf("[BotManager] Stale Python state file %s deleted on startup to sync with Go", stateFile)
		} else if !os.IsNotExist(err) {
			log.Printf("[BotManager] Warning: could not delete state file %s: %v", stateFile, err)
		}
	}

	// Spawn Python Client
	cmd := exec.Command("../venv/bin/python3", "../strategy-python/grpc/client.py")
	cmd.Env = append(os.Environ(),
		"PYTHONUNBUFFERED=1",
		"SYMBOL="+symbol,
	)
	if entryOffset := os.Getenv("ENTRY_OFFSET_PCT"); entryOffset != "" {
		cmd.Env = append(cmd.Env, "ENTRY_OFFSET_PCT="+entryOffset)
	}

	if err := os.MkdirAll("../log", 0755); err != nil {
		log.Printf("[BotManager] Failed to create log directory: %v", err)
	}

	dateStr := time.Now().Format("2006-01-02")
	logFile, err := os.Create(fmt.Sprintf("../log/python_%s_%s.log", symbol, dateStr))
	if err == nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	} else {
		log.Printf("[BotManager] Failed to create log file for %s: %v", symbol, err)
	}

	bot.Cmd = cmd

	go func() {
		defer func() {
			if logFile != nil {
				logFile.Close()
			}
		}()
		if err := cmd.Start(); err != nil {
			log.Printf("[BotManager] Failed to start Python client for %s: %v", symbol, err)
			return
		}
		log.Printf("[BotManager] Successfully spawned Python client for %s (PID: %d)", symbol, cmd.Process.Pid)
		_ = cmd.Wait()
		log.Printf("[BotManager] Python client for %s exited", symbol)
	}()

	if bm.OnStateChange != nil {
		go bm.OnStateChange()
	}

	return nil
}

// RemoveBot stops and removes a bot pipeline.
func (bm *BotManager) RemoveBot(symbol string) error {
	bm.mu.Lock()
	defer bm.mu.Unlock()

	bot, exists := bm.bots[symbol]
	if !exists {
		return fmt.Errorf("bot for symbol %s not found", symbol)
	}

	// Cancel all orders and close positions
	cleared := bot.TrailingMgr.ClearTrailsForSymbol(symbol)
	if len(cleared) > 0 {
		_ = bm.client.CancelAllOrders(symbol)
		for _, trail := range cleared {
			escapeSide := "SELL"
			if trail.Side == "SELL" {
				escapeSide = "BUY"
			}
			_, _ = bm.client.PlaceEmergencyStopMarket(trail.Symbol, escapeSide, trail.Qty)
		}
	}

	// Kill Python client process
	if bot.Cmd != nil && bot.Cmd.Process != nil {
		log.Printf("[BotManager] Killing Python client for %s (PID: %d)", symbol, bot.Cmd.Process.Pid)
		_ = bot.Cmd.Process.Kill()
	}

	if bot.Shm != nil {
		bot.Shm.Close()
	}

	delete(bm.bots, symbol)
	log.Printf("[BotManager] Removed bot for %s", symbol)

	if bm.OnStateChange != nil {
		go bm.OnStateChange()
	}

	return nil
}

// GetBot retrieves a bot instance by symbol (read-locked).
func (bm *BotManager) GetBot(symbol string) *BotInstance {
	bm.mu.RLock()
	defer bm.mu.RUnlock()
	return bm.bots[symbol]
}

// ListBots returns summaries of all tracked bots.
func (bm *BotManager) ListBots() []BotSummary {
	bm.mu.RLock()
	defer bm.mu.RUnlock()

	summaries := make([]BotSummary, 0, len(bm.bots))
	for _, bot := range bm.bots {
		bot.mu.RLock()
		trails := bot.TrailingMgr.GetActiveTrails()
		hasPos := false
		for _, t := range trails {
			if t.Filled {
				hasPos = true
				break
			}
		}
		summaries = append(summaries, BotSummary{
			Symbol:      bot.Symbol,
			IsActive:    bot.Config.IsActive,
			HasPosition: hasPos,
			Capital:     bot.Config.Capital,
		})
		bot.mu.RUnlock()
	}
	return summaries
}

// GetSymbols returns all tracked symbols.
func (bm *BotManager) GetSymbols() []string {
	bm.mu.RLock()
	defer bm.mu.RUnlock()

	symbols := make([]string, 0, len(bm.bots))
	for sym := range bm.bots {
		symbols = append(symbols, sym)
	}
	return symbols
}

// SetBotActive toggles trading on/off for a specific bot.
func (bm *BotManager) SetBotActive(symbol string, active bool) error {
	bm.mu.RLock()
	bot, exists := bm.bots[symbol]
	bm.mu.RUnlock()

	if !exists {
		return fmt.Errorf("bot for symbol %s not found", symbol)
	}

	bot.mu.Lock()
	bot.Config.IsActive = active
	bot.mu.Unlock()

	log.Printf("[BotManager] Bot %s trading set to active=%t", symbol, active)
	if bm.OnStateChange != nil {
		go bm.OnStateChange()
	}
	return nil
}

// UpdateBotConfig updates the configuration of a specific bot.
func (bm *BotManager) UpdateBotConfig(symbol string, config BotConfig) error {
	bm.mu.RLock()
	bot, exists := bm.bots[symbol]
	bm.mu.RUnlock()

	if !exists {
		return fmt.Errorf("bot for symbol %s not found", symbol)
	}

	bot.mu.Lock()
	bot.Config = config
	bot.TrailingMgr.SetStdThreshold(config.StdThreshold)
	bot.mu.Unlock()

	log.Printf("[BotManager] Updated config for %s: capital=%.2f, wallSens=%.2f, stdThresh=%.2f, active=%t",
		symbol, config.Capital, config.WallSensitivity, config.StdThreshold, config.IsActive)
	if bm.OnStateChange != nil {
		go bm.OnStateChange()
	}
	return nil
}

// GetAllTelemetry collects telemetry snapshots from all bots.
func (bm *BotManager) GetAllTelemetry() map[string]*BotTelemetry {
	bm.mu.RLock()
	defer bm.mu.RUnlock()

	result := make(map[string]*BotTelemetry, len(bm.bots))
	depth := getTelemetryDepth()

	for sym, bot := range bm.bots {
		bot.mu.RLock()
		bids, asks := bot.Book.GetSnapshot(depth)

		formattedBids := make([][2]float64, len(bids))
		for i, b := range bids {
			formattedBids[i] = [2]float64{b.Price, b.Quantity}
		}
		formattedAsks := make([][2]float64, len(asks))
		for i, a := range asks {
			formattedAsks[i] = [2]float64{a.Price, a.Quantity}
		}

		// Position from trailing manager
		trails := bot.TrailingMgr.GetActiveTrails()
		var hasPos bool
		var pSide string
		var pEntry, pQty, tpVal, peakVal float64
		for _, t := range trails {
			if t.Filled {
				hasPos = true
				pSide = t.Side
				pEntry = t.EntryPrice
				pQty = t.Qty
				tpVal = t.TPPrice
				peakVal = t.PeakPrice
				break
			}
		}

		// Calculate walls
		sWall := detectStrongestWall(formattedBids, bot.Config.StdThreshold, true)
		rWall := detectStrongestWall(formattedAsks, bot.Config.StdThreshold, false)

		result[sym] = &BotTelemetry{
			Bids:            formattedBids,
			Asks:            formattedAsks,
			Symbol:          sym,
			IsActive:        bot.Config.IsActive,
			HasPosition:     hasPos,
			PositionSide:    pSide,
			PositionEntry:   pEntry,
			PositionQty:     pQty,
			TPPrice:         tpVal,
			PeakPrice:       peakVal,
			Capital:         bot.Config.Capital,
			WallSensitivity: bot.Config.WallSensitivity,
			StdThreshold:    bot.Config.StdThreshold,
			RiskThreshold:   bot.Config.RiskThreshold,
			SupportWall:     sWall,
			ResistanceWall:  rWall,
			Orders:          bot.TrailingMgr.GetActiveOrders(),
		}
		bot.mu.RUnlock()
	}

	return result
}

// RestoreBotTrails restores active trailing states for a specific bot.
func (bm *BotManager) RestoreBotTrails(symbol string, trails map[string]execution.TrailState) {
	bm.mu.RLock()
	bot, exists := bm.bots[symbol]
	bm.mu.RUnlock()

	if !exists {
		return
	}

	bot.TrailingMgr.RestoreTrails(trails)
	log.Printf("[BotManager] Restored %d active trails for %s", len(trails), symbol)
}

// GetAllTrailsMaps returns all active trails for persistence.
func (bm *BotManager) GetAllTrailsMaps() map[string]map[string]execution.TrailState {
	bm.mu.RLock()
	defer bm.mu.RUnlock()

	result := make(map[string]map[string]execution.TrailState, len(bm.bots))
	for sym, bot := range bm.bots {
		result[sym] = bot.TrailingMgr.GetActiveTrailsMap()
	}
	return result
}

// EmergencyStopBot cancels all orders and closes all positions for a specific bot.
func (bm *BotManager) EmergencyStopBot(symbol string, reason string) error {
	log.Printf(
		"🚨 EMERGENCY STOP BOT CALLED FOR %s | Reason=%s | Method=EmergencyStopBot(symbol=%q, reason=%q)",
		symbol,
		reason,
		symbol,
		reason,
	)
	bm.mu.RLock()
	bot, exists := bm.bots[symbol]
	bm.mu.RUnlock()

	if !exists {
		return fmt.Errorf("bot for symbol %s not found", symbol)
	}

	if reason == "KILL_SWITCH" {
		hasActiveTrailing := false
		for _, trail := range bot.TrailingMgr.GetActiveTrails() {
			if trail.TrailingActivated {
				hasActiveTrailing = true
				break
			}
		}
		if !hasActiveTrailing {
			log.Printf("[BotManager] Ignore KILL_SWITCH for %s because Trailing is not activated yet (still in WAIT_CONFIRMATION).", symbol)
			return nil
		}
	}

	bot.mu.Lock()
	bot.Config.IsActive = false
	bot.mu.Unlock()

	// Cancel all orders
	if err := bm.client.CancelAllOrders(symbol); err != nil {
		log.Printf("[BotManager] Failed to cancel orders for %s: %v", symbol, err)
	}

	// Close positions
	cleared := bot.TrailingMgr.ClearTrailsForSymbol(symbol)
	for _, trail := range cleared {
		if !trail.Filled {
			log.Printf("[BotManager] Symbol=%s | Method=EmergencyStopBot | Pending entry order was not filled. Skipping market exit order.", symbol)
			continue
		}
		escapeSide := "SELL"
		if trail.Side == "SELL" {
			escapeSide = "BUY"
		}
		log.Printf("[EXIT] Symbol=%s Reason=%s | Method=EmergencyStopBot | Params=(symbol=%q, reason=%q) | Side=%s Qty=%.4f", symbol, reason, symbol, reason, trail.Side, trail.Qty)
		_, err := bm.client.PlaceEmergencyStopMarket(trail.Symbol, escapeSide, trail.Qty)
		if err != nil {
			log.Printf("[BotManager] Emergency market order failed: %v", err)
		}
	}

	if bm.OnStateChange != nil {
		go bm.OnStateChange()
	}

	return nil
}

// EmergencyStopAll stops all bots.
func (bm *BotManager) EmergencyStopAll() {
	bm.mu.RLock()
	symbols := make([]string, 0, len(bm.bots))
	for sym := range bm.bots {
		symbols = append(symbols, sym)
	}
	bm.mu.RUnlock()

	for _, sym := range symbols {
		_ = bm.EmergencyStopBot(sym, "EMERGENCY_STOP_ALL")
	}
}

// Shutdown terminates all active bot pipelines and kills their Python strategy processes.
func (bm *BotManager) Shutdown() {
	bm.mu.Lock()
	defer bm.mu.Unlock()
	for _, bot := range bm.bots {
		if bot.Cmd != nil && bot.Cmd.Process != nil {
			log.Printf("[BotManager] Shutting down: killing Python client for %s (PID: %d)", bot.Symbol, bot.Cmd.Process.Pid)
			_ = bot.Cmd.Process.Kill()
		}
		if bot.Shm != nil {
			bot.Shm.Close()
		}
	}
}

// GetBotConfig returns the current config for a specific bot.
func (bm *BotManager) GetBotConfig(symbol string) (BotConfig, bool) {
	bm.mu.RLock()
	bot, exists := bm.bots[symbol]
	bm.mu.RUnlock()

	if !exists {
		return BotConfig{}, false
	}

	bot.mu.RLock()
	defer bot.mu.RUnlock()
	return bot.Config, true
}

// detectStrongestWall finds the price level with abnormally high volume.
func detectStrongestWall(levels [][2]float64, stdThreshold float64, isBuy bool) float64 {
	if len(levels) < 2 {
		return 0.0
	}
	var sumQty float64
	for _, l := range levels {
		sumQty += l[1]
	}
	mean := sumQty / float64(len(levels))

	var sumSqDiff float64
	for _, l := range levels {
		diff := l[1] - mean
		sumSqDiff += diff * diff
	}
	stdDev := math.Sqrt(sumSqDiff / float64(len(levels)))

	limit := mean + stdThreshold*stdDev

	var wallPrice float64
	if isBuy {
		for _, l := range levels {
			if l[1] >= limit && l[1] > 0 {
				if wallPrice == 0.0 || l[0] > wallPrice {
					wallPrice = l[0]
				}
			}
		}
	} else {
		for _, l := range levels {
			if l[1] >= limit && l[1] > 0 {
				if wallPrice == 0.0 || l[0] < wallPrice {
					wallPrice = l[0]
				}
			}
		}
	}
	return wallPrice
}

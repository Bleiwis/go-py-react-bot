package execution

import (
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lewisbernal/trading-bot/backend-go/exchange"
	pb "github.com/lewisbernal/trading-bot/backend-go/grpc/trading"
	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

// TrailState tracks the state of a virtual trailing position.
type TrailState struct {
	Symbol              string
	Side                string // "BUY" or "SELL" of the parent position (TP order is opposite side)
	EntryPrice          float64
	TPOrderId           string  // ID of the TP limit order
	TPPrice             float64 // Current trailing stop trigger price
	StopOrderId         string  // ID of the Stop Market order
	StopPrice           float64 // Stop Loss trigger price
	PeakPrice           float64 // Highest price reached for Long (or lowest for Short)
	Qty                 float64
	Offset              float64 // Trailing offset distance (in price units, e.g. 10.0 USDT)
	Armed               bool
	MaxGainPct          float64
	RetraceHits         int
	Filled              bool
	LastChecked         time.Time
	StopRetryAt         time.Time
	ActivationPrice     float64
	TrailingActivated   bool
	ActivationTimestamp time.Time
	TPOrderPlacedAt     time.Time
	LastTPAmendAt       time.Time
	TPAmendInFlight     bool
	TPAmendFailures     int
	ExitInProgress      bool
}

// OpenOrder represents an active or recently-closed exchange order.
type OpenOrder struct {
	ID        string  `json:"id"`
	Symbol    string  `json:"symbol"`
	Side      string  `json:"side"`
	OrderType string  `json:"orderType"`
	Qty       float64 `json:"quantity"`
	Price     float64 `json:"price"`
	Status    string  `json:"status"`
	CreatedAt int64   `json:"createdAt"`
}

// TrailingManager handles active trailing state machines and Cancel/Replace loops.
type TrailingManager struct {
	client                *exchange.BybitClient
	book                  *lob.OrderBook
	activeTrails          map[string]*TrailState
	activeOrders          map[string]*OpenOrder
	mu                    sync.Mutex
	running               bool
	makerFeePct           float64
	takerFeePct           float64
	minNetGainPct         float64
	retraceTicks          int
	OnStateChange         func()
	tpPct                 float64
	slPct                 float64
	stdThreshold          float64
	tpReplaceCooldown     time.Duration
	tpReplaceMinTicks     int
	tpOnlyImproveFillProb bool
	tpNoFillTimeout       time.Duration
	tpMaxAmendFailures    int
}

// NewTrailingManager creates a new TrailingManager.
func NewTrailingManager(client *exchange.BybitClient, book *lob.OrderBook) *TrailingManager {
	makerFeePct := readPositiveFloatEnv("TRAILING_MAKER_FEE_PCT", 0.10)
	takerFeePct := readPositiveFloatEnv("TRAILING_TAKER_FEE_PCT", 0.10)
	minNetGainPct := readPositiveFloatEnv("TRAILING_MIN_NET_PROFIT_PCT", 0.05)
	retraceTicks := readPositiveIntEnv("TRAILING_RETRACE_CONFIRM_TICKS", 2)
	tpPct := readPositiveFloatEnv("TRAILING_TP_PCT", 0.80)
	slPct := readPositiveFloatEnv("TRAILING_SL_PCT", 0.80)
	stdThreshold := readPositiveFloatEnv("STD_THRESHOLD", 2.5)
	tpReplaceCooldownMs := readPositiveIntEnv("TRAILING_TP_REPLACE_COOLDOWN_MS", 1500)
	tpReplaceMinTicks := readPositiveIntEnv("TRAILING_TP_REPLACE_MIN_TICKS", 3)
	tpOnlyImproveFillProb := readBoolEnv("TRAILING_TP_ONLY_IMPROVE_FILL_PROB", true)
	tpNoFillTimeoutSec := readNonNegativeIntEnv("TRAILING_TP_NO_FILL_TIMEOUT_S", 120)
	tpMaxAmendFailures := readPositiveIntEnv("TRAILING_TP_MAX_AMEND_FAILURES", 4)

	return &TrailingManager{
		client:                client,
		book:                  book,
		activeTrails:          make(map[string]*TrailState),
		activeOrders:          make(map[string]*OpenOrder),
		makerFeePct:           makerFeePct,
		takerFeePct:           takerFeePct,
		minNetGainPct:         minNetGainPct,
		retraceTicks:          retraceTicks,
		tpPct:                 tpPct,
		slPct:                 slPct,
		stdThreshold:          stdThreshold,
		tpReplaceCooldown:     time.Duration(tpReplaceCooldownMs) * time.Millisecond,
		tpReplaceMinTicks:     tpReplaceMinTicks,
		tpOnlyImproveFillProb: tpOnlyImproveFillProb,
		tpNoFillTimeout:       time.Duration(tpNoFillTimeoutSec) * time.Second,
		tpMaxAmendFailures:    tpMaxAmendFailures,
	}
}

func readPositiveFloatEnv(key string, fallback float64) float64 {
	if raw := os.Getenv(key); raw != "" {
		if parsed, err := strconv.ParseFloat(raw, 64); err == nil && parsed > 0 {
			return parsed
		}
	}
	return fallback
}

func readPositiveIntEnv(key string, fallback int) int {
	if raw := os.Getenv(key); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			return parsed
		}
	}
	return fallback
}

func readNonNegativeIntEnv(key string, fallback int) int {
	if raw := os.Getenv(key); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 0 {
			return parsed
		}
	}
	return fallback
}

func readBoolEnv(key string, fallback bool) bool {
	raw := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	if raw == "" {
		return fallback
	}
	switch raw {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

// SetStdThreshold dynamically updates the standard deviation threshold for wall detection.
func (tm *TrailingManager) SetStdThreshold(threshold float64) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if threshold > 0 {
		tm.stdThreshold = threshold
	}
}

// detectResistancePrice checks if a resistance wall exists in the orderbook.
func (tm *TrailingManager) detectResistancePrice(bids []*pb.LimitLevel, asks []*pb.LimitLevel, side string, stdThreshold float64) (float64, bool) {
	if side == "BUY" {
		price := detectStrongestWallHelper(asks, stdThreshold, false)
		return price, price > 0.0
	} else {
		price := detectStrongestWallHelper(bids, stdThreshold, true)
		return price, price > 0.0
	}
}

func detectStrongestWallHelper(levels []*pb.LimitLevel, stdThreshold float64, isBuy bool) float64 {
	if len(levels) < 2 {
		return 0.0
	}
	var sumQty float64
	for _, l := range levels {
		sumQty += l.Quantity
	}
	mean := sumQty / float64(len(levels))

	var sumSqDiff float64
	for _, l := range levels {
		diff := l.Quantity - mean
		sumSqDiff += diff * diff
	}
	stdDev := math.Sqrt(sumSqDiff / float64(len(levels)))

	limit := mean + stdThreshold*stdDev

	var wallPrice float64
	if isBuy {
		for _, l := range levels {
			if l.Quantity >= limit && l.Quantity > 0 {
				if wallPrice == 0.0 || l.Price > wallPrice {
					wallPrice = l.Price
				}
			}
		}
	} else {
		for _, l := range levels {
			if l.Quantity >= limit && l.Quantity > 0 {
				if wallPrice == 0.0 || l.Price < wallPrice {
					wallPrice = l.Price
				}
			}
		}
	}
	return wallPrice
}

func (tm *TrailingManager) requiredGrossGainPct() float64 {
	return tm.makerFeePct + tm.takerFeePct + tm.minNetGainPct
}

// CalculateActivationThreshold returns the gross gain pct threshold required to activate trailing.
func (tm *TrailingManager) CalculateActivationThreshold() float64 {
	return tm.makerFeePct + tm.takerFeePct + tm.minNetGainPct
}

func grossGainPct(side string, entryPrice float64, exitPrice float64) float64 {
	if entryPrice <= 0 {
		return 0
	}
	if side == "BUY" {
		return ((exitPrice - entryPrice) / entryPrice) * 100.0
	}
	return ((entryPrice - exitPrice) / entryPrice) * 100.0
}

func (tm *TrailingManager) shouldRepriceToImproveFill(side string, oldPrice float64, newPrice float64) bool {
	if oldPrice <= 0 || newPrice <= 0 {
		return true
	}
	if side == "BUY" {
		// TP side is SELL for long; lower ask generally improves fill probability.
		return newPrice < oldPrice
	}
	// TP side is BUY for short; higher bid generally improves fill probability.
	return newPrice > oldPrice
}

func (tm *TrailingManager) amendTPOrder(parentId string, orderId string, symbol string, newPrice float64, qty float64) {
	var finalQty float64
	finalQty = qty

	if !tm.client.IsSimulated() {
		baseCoin := strings.TrimSuffix(symbol, "USDT")
		if balances, err := tm.client.GetSpotBalance(); err == nil {
			if bal, ok := balances[baseCoin]; ok {
				if bal < finalQty {
					log.Printf("[STATE MACHINE] Spot balance of %s (%.6f) is less than amend quantity (%.6f). Capping.", baseCoin, bal, finalQty)
					qtyPrecision, _ := tm.client.GetSymbolPrecisions(symbol)
					pow := math.Pow(10, float64(qtyPrecision))
					finalQty = math.Floor(bal*pow) / pow
				}
			}
		}
	}

	if finalQty <= 0 {
		log.Printf("[STATE MACHINE] Capped amend quantity is <= 0 for %s. Skipping amend.", symbol)
		tm.mu.Lock()
		if currentTrail, exists := tm.activeTrails[parentId]; exists {
			currentTrail.TPAmendInFlight = false
			currentTrail.TPAmendFailures++
		}
		tm.mu.Unlock()
		return
	}

	if err := tm.client.AmendOrder(orderId, symbol, newPrice, finalQty); err != nil {
		log.Printf("[STATE MACHINE] Failed to amend TP order %s for %s: %v", orderId, symbol, err)
		tm.mu.Lock()
		if currentTrail, exists := tm.activeTrails[parentId]; exists {
			currentTrail.TPAmendInFlight = false
			currentTrail.TPAmendFailures++
		}
		tm.mu.Unlock()
		return
	}

	tm.mu.Lock()
	if currentTrail, exists := tm.activeTrails[parentId]; exists {
		currentTrail.TPPrice = newPrice
		currentTrail.Qty = finalQty
		currentTrail.TPAmendInFlight = false
		currentTrail.TPAmendFailures = 0
	}
	tm.mu.Unlock()

	log.Printf("[STATE MACHINE] TP order %s amended successfully to %.6f (Qty: %.4f)", orderId, newPrice, finalQty)
	if tm.OnStateChange != nil {
		go tm.OnStateChange()
	}
}

func (tm *TrailingManager) forceTrailExit(trail *TrailState, parentId string, reason string) {
	if trail.ExitInProgress {
		return
	}
	trail.ExitInProgress = true

	log.Printf("[STATE MACHINE] Force exit armed for %s (parent=%s) reason=%s", trail.Symbol, parentId, reason)

	tm.capQtyToBalance(trail)
	qty := trail.Qty
	targetSymbol := trail.Symbol
	targetTPOrderID := trail.TPOrderId
	targetStopOrderID := trail.StopOrderId
	positionSide := trail.Side

	if qty <= 0 {
		log.Printf("[STATE MACHINE] Force exit aborted for %s: qty <= 0", targetSymbol)
		trail.ExitInProgress = false
		return
	}

	trail.TPOrderId = ""
	trail.TPPrice = 0.0
	trail.TPOrderPlacedAt = time.Time{}
	trail.LastTPAmendAt = time.Time{}
	trail.TPAmendInFlight = false

	go func(symbol string, tpOrderID string, stopOrderID string, side string, exitQty float64, pID string, why string) {
		if tpOrderID != "" && tpOrderID != "replacing..." {
			_ = tm.client.CancelOrder(symbol, tpOrderID)
		}
		if !tm.client.IsSimulated() && stopOrderID != "" {
			_ = tm.client.CancelOrder(symbol, stopOrderID)
		}

		escapeSide := "SELL"
		if side == "SELL" {
			escapeSide = "BUY"
		}

		log.Printf("[EXIT] Symbol=%s Reason=%s | Method=forceTrailExit | EscapeSide=%s Qty=%.4f", symbol, why, escapeSide, exitQty)
		_, err := tm.client.PlaceEmergencyStopMarket(symbol, escapeSide, exitQty)

		tm.mu.Lock()
		if currentTrail, exists := tm.activeTrails[pID]; exists {
			if err != nil {
				log.Printf("[STATE MACHINE] Force exit failed for %s: %v", symbol, err)
				currentTrail.ExitInProgress = false
			} else {
				delete(tm.activeTrails, pID)
			}
		}
		tm.mu.Unlock()

		if tm.OnStateChange != nil {
			go tm.OnStateChange()
		}
	}(targetSymbol, targetTPOrderID, targetStopOrderID, positionSide, qty, parentId, reason)
}

// Start launches the background trailing monitoring loop.
func (tm *TrailingManager) Start() {
	tm.mu.Lock()
	if tm.running {
		tm.mu.Unlock()
		return
	}
	tm.running = true
	tm.mu.Unlock()

	// Initial sync of open orders from Bybit REST API
	go func() {
		orders, err := tm.client.GetOpenOrders(tm.book.Symbol)
		if err != nil {
			log.Printf("[STATE MACHINE] Error initializing open orders for %s: %v", tm.book.Symbol, err)
			return
		}
		if len(orders) > 0 {
			tm.mu.Lock()
			for _, o := range orders {
				tm.activeOrders[o.OrderId] = &OpenOrder{
					ID:        o.OrderId,
					Symbol:    o.Symbol,
					Side:      o.Side,
					OrderType: o.OrderType,
					Qty:       o.Qty,
					Price:     o.Price,
					Status:    o.Status,
					CreatedAt: o.CreatedTime,
				}
			}
			tm.mu.Unlock()
			if tm.OnStateChange != nil {
				tm.OnStateChange()
			}
		}
	}()

	go tm.runLoop()
}

// RestoreTrails sets the active trailing states from a persisted state.
func (tm *TrailingManager) RestoreTrails(trails map[string]TrailState) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	for k, v := range trails {
		if strings.EqualFold(v.Side, "SELL") {
			log.Printf("[STATE MACHINE] Skipping restored short trail %s for %s in spot-only mode", k, v.Symbol)
			continue
		}
		val := v
		tm.activeTrails[k] = &val
	}
}

// AddTrail registers a new order to trail. We assume parent order is filled.
func (tm *TrailingManager) AddTrail(parentOrderId string, side string, entryPrice float64, qty float64, offset float64) {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	var initialSL float64
	if side == "BUY" {
		initialSL = entryPrice * (1.0 - tm.slPct/100.0)
	} else {
		initialSL = entryPrice * (1.0 + tm.slPct/100.0)
	}

	adjustedQty := qty
	if side == "BUY" {
		// Bybit Spot fee is typically 0.1%. We deduct a 0.15% cushion (1.5x of 0.10% min fee)
		// to guarantee we never trigger Insufficient Balance errors on exits due to fee deductions.
		feePct := tm.takerFeePct
		if feePct < 0.10 {
			feePct = 0.10
		}
		cushionPct := feePct * 1.5
		adjustedQty = qty * (1.0 - (cushionPct / 100.0))

		// Enforce quantity precision (truncate instead of round to prevent balance errors)
		qtyPrecision, _ := tm.client.GetSymbolPrecisions(tm.book.Symbol)
		pow := math.Pow(10, float64(qtyPrecision))
		adjustedQty = math.Floor(adjustedQty*pow) / pow

		log.Printf("[STATE MACHINE] Adjusted trail Qty for %s from %.4f to %.4f (applied %.3f%% fee cushion)", tm.book.Symbol, qty, adjustedQty, cushionPct)
	}

	activationPct := tm.CalculateActivationThreshold()
	var activationPrice float64
	if side == "BUY" {
		activationPrice = entryPrice * (1.0 + activationPct/100.0)
	} else {
		activationPrice = entryPrice * (1.0 - activationPct/100.0)
	}

	state := &TrailState{
		Symbol:            tm.book.Symbol,
		Side:              side,
		EntryPrice:        entryPrice,
		TPOrderId:         "",
		TPPrice:           0.0,
		StopOrderId:       "",
		StopPrice:         initialSL,
		PeakPrice:         entryPrice,
		Qty:               adjustedQty,
		Offset:            offset,
		Armed:             false,
		MaxGainPct:        0,
		RetraceHits:       0,
		Filled:            tm.client.IsSimulated(),
		ActivationPrice:   activationPrice,
		TrailingActivated: false,
	}

	tm.activeTrails[parentOrderId] = state
	log.Printf("[STATE MACHINE] Initialized position for %s: Side=%s, Entry=%.6f, Qty=%.4f (Original: %.4f), InitialStop=%.6f, ActivationPrice=%.6f",
		tm.book.Symbol, side, entryPrice, adjustedQty, qty, initialSL, activationPrice)

	if tm.client.IsSimulated() {
		if ord, exists := tm.activeOrders[parentOrderId]; exists {
			ord.Status = "Filled"
		}
	}

	if tm.OnStateChange != nil {
		go tm.OnStateChange()
	}
}

// capQtyToBalance checks the actual spot balance of the base asset and caps the quantity of the trail to that balance.
func (tm *TrailingManager) capQtyToBalance(trail *TrailState) {
	if tm.client.IsSimulated() {
		return
	}
	baseCoin := strings.TrimSuffix(trail.Symbol, "USDT")
	balances, err := tm.client.GetSpotBalance()
	if err != nil {
		log.Printf("[STATE MACHINE] Warning: failed to fetch spot balance to validate quantity: %v", err)
		return
	}
	if bal, ok := balances[baseCoin]; ok {
		if bal < trail.Qty {
			log.Printf("[STATE MACHINE] Available Spot balance of %s (%.6f) is less than trail quantity (%.6f). Capping quantity.", baseCoin, bal, trail.Qty)

			qtyPrecision, _ := tm.client.GetSymbolPrecisions(trail.Symbol)
			pow := math.Pow(10, float64(qtyPrecision))
			adjustedQty := math.Floor(bal*pow) / pow

			trail.Qty = adjustedQty
		}
	}
}

// runLoop monitors market prices and executes Cancel/Replace commands.
func (tm *TrailingManager) runLoop() {
	ticker := time.NewTicker(200 * time.Millisecond) // Poll best bid/ask
	defer ticker.Stop()

	for range ticker.C {
		tm.mu.Lock()
		if len(tm.activeTrails) == 0 {
			tm.mu.Unlock()
			continue
		}

		bids, asks := tm.book.GetSnapshot(50) // snapshot depth of 50
		if len(bids) == 0 || len(asks) == 0 {
			tm.mu.Unlock()
			continue
		}

		currentBid := bids[0].Price
		currentAsk := asks[0].Price
		midPrice := (currentBid + currentAsk) / 2.0

		for parentId, trail := range tm.activeTrails {
			if !trail.Filled {
				if time.Since(trail.LastChecked) < 2*time.Second {
					continue
				}
				trail.LastChecked = time.Now()

				// Query Bybit asynchronously outside the mutex lock to prevent blocking
				go func(sym string, pid string) {
					status, err := tm.client.GetOrderStatus(sym, pid)
					if err != nil {
						log.Printf("[STATE MACHINE] Error checking status of parent order %s: %v", pid, err)
						return
					}
					log.Printf("[STATE MACHINE] HTTP Poll for parent order %s returned status: %s", pid, status)
					tm.UpdateTrailStatus(pid, status)
				}(trail.Symbol, parentId)
				continue
			}

			// 1. Place Stop Loss immediately if not already placed
			if trail.StopOrderId == "" {
				if !trail.StopRetryAt.IsZero() && time.Now().Before(trail.StopRetryAt) {
					continue
				}

				stopSide := "SELL"
				if trail.Side == "SELL" {
					stopSide = "BUY"
				}
				tm.capQtyToBalance(trail)
				if trail.Qty <= 0 {
					log.Printf("[STATE MACHINE] Capped Stop Loss quantity is <= 0 for %s. Skipping order.", trail.Symbol)
					continue
				}
				log.Printf("[STATE MACHINE] Placing resting Stop Loss Market order (%s) at %.6f (Qty: %.4f) for parent %s",
					stopSide, trail.StopPrice, trail.Qty, parentId)

				stopOrderId, err := tm.client.PlaceStopMarketOrder(stopSide, trail.Symbol, trail.StopPrice, trail.Qty)
				if err != nil {
					trail.StopRetryAt = time.Now().Add(2 * time.Second)
					log.Printf("[STATE MACHINE] Failed to place Stop Loss Market order for %s (side=%s qty=%.4f stop=%.6f). Retrying in 2s: %v", trail.Symbol, stopSide, trail.Qty, trail.StopPrice, err)
					continue
				}
				trail.StopOrderId = stopOrderId
				trail.StopRetryAt = time.Time{}
				if tm.OnStateChange != nil {
					go tm.OnStateChange()
				}
			}

			// Check Trailing Stop Activation
			grossProfit := grossGainPct(trail.Side, trail.EntryPrice, midPrice)
			activationPct := tm.CalculateActivationThreshold()

			if !trail.TrailingActivated {
				if grossProfit >= activationPct {
					trail.TrailingActivated = true
					trail.ActivationTimestamp = time.Now()
					log.Printf(`{"type":"TRAILING_ACTIVATED","symbol":%q,"profit_pct":%.4f}`, trail.Symbol, grossProfit)
				} else {
					// Periodic throttle logs
					if time.Since(trail.LastChecked) >= 2*time.Second {
						log.Printf(`{"type":"TRAILING_PENDING","symbol":%q,"profit_pct":%.4f,"activation_pct":%.4f,"activated":false}`,
							trail.Symbol, grossProfit, activationPct)
						trail.LastChecked = time.Now()
					}
				}
			}

			if trail.TrailingActivated {
				if tm.tpNoFillTimeout > 0 && !trail.ExitInProgress && trail.TPOrderId != "" && trail.TPOrderId != "replacing..." && !trail.TPOrderPlacedAt.IsZero() {
					if time.Since(trail.TPOrderPlacedAt) >= tm.tpNoFillTimeout {
						tm.forceTrailExit(trail, parentId, "TP_NO_FILL_TIMEOUT")
						continue
					}
				}

				if tm.tpMaxAmendFailures > 0 && !trail.ExitInProgress && trail.TPAmendFailures >= tm.tpMaxAmendFailures {
					tm.forceTrailExit(trail, parentId, "TP_AMEND_FAILURES")
					continue
				}

				// 2. Resistance Engine Analysis
				resPrice, resFound := tm.detectResistancePrice(bids, asks, trail.Side, tm.stdThreshold)

				if resFound {
					// Enforce precision
					_, pricePrecision := tm.client.GetSymbolPrecisions(trail.Symbol)
					resPriceStr := strconv.FormatFloat(resPrice, 'f', pricePrecision, 64)
					resPrice, _ = strconv.ParseFloat(resPriceStr, 64)

					tpSide := "SELL"
					if trail.Side == "SELL" {
						tpSide = "BUY"
					}

					if trail.TPOrderId == "" {
						// Resistance Found -> Place resting TP Limit order
						tm.capQtyToBalance(trail)
						if trail.Qty <= 0 {
							log.Printf("[STATE MACHINE] Capped TP Limit quantity is <= 0 for %s. Skipping order.", trail.Symbol)
							continue
						}
						log.Printf("[STATE MACHINE] Resistance found at %.6f. Placing TP Limit order (%s) for parent %s (Qty: %.4f)",
							resPrice, tpSide, parentId, trail.Qty)

						tpOrderId, placedPrice, _, err := tm.client.PlaceOrder(tpSide, trail.Symbol, resPrice, trail.Qty, "Limit")
						if err != nil {
							log.Printf("[STATE MACHINE] Failed to place TP Limit order: %v", err)
						} else {
							trail.TPOrderId = tpOrderId
							trail.TPPrice = placedPrice
							trail.TPOrderPlacedAt = time.Now()
							trail.LastTPAmendAt = time.Time{}
							trail.TPAmendInFlight = false
							trail.TPAmendFailures = 0
							if tm.OnStateChange != nil {
								go tm.OnStateChange()
							}
						}
					} else if trail.TPOrderId != "replacing..." && resPrice != trail.TPPrice {
						if trail.TPAmendInFlight {
							continue
						}

						if tm.tpReplaceCooldown > 0 && !trail.LastTPAmendAt.IsZero() && time.Since(trail.LastTPAmendAt) < tm.tpReplaceCooldown {
							continue
						}

						minDelta := 0.0
						if currentAsk > currentBid {
							minDelta = (currentAsk - currentBid) * float64(tm.tpReplaceMinTicks)
						}
						if minDelta <= 0 {
							baseDelta := math.Abs(trail.TPPrice) * 0.0005 // 5 bps fallback when spread is unavailable
							if baseDelta <= 0 {
								baseDelta = 0.0000001
							}
							minDelta = baseDelta
						}
						if math.Abs(resPrice-trail.TPPrice) < minDelta {
							continue
						}

						if tm.tpOnlyImproveFillProb && !tm.shouldRepriceToImproveFill(trail.Side, trail.TPPrice, resPrice) {
							continue
						}

						trail.TPAmendInFlight = true
						trail.LastTPAmendAt = time.Now()

						go tm.amendTPOrder(parentId, trail.TPOrderId, trail.Symbol, resPrice, trail.Qty)
					}
				} else {
					// No Resistance Found -> Hold Position (cancel resting TP if active)
					if trail.TPOrderId != "" && trail.TPOrderId != "replacing..." && !trail.TPAmendInFlight {
						log.Printf("[STATE MACHINE] No resistance found. Canceling TP order %s and holding position.", trail.TPOrderId)
						oldOrderId := trail.TPOrderId
						trail.TPOrderId = ""
						trail.TPPrice = 0.0
						trail.TPOrderPlacedAt = time.Time{}
						trail.LastTPAmendAt = time.Time{}
						trail.TPAmendInFlight = false

						go func(sym string, oldId string) {
							_ = tm.client.CancelOrder(sym, oldId)
						}(trail.Symbol, oldOrderId)
					}
				}
			}

			// 3. Stop Loss Monitor (fail-safe check)
			isStopLossTriggered := false
			if trail.Side == "BUY" {
				if midPrice <= trail.StopPrice {
					isStopLossTriggered = true
				}
			} else {
				if midPrice >= trail.StopPrice {
					isStopLossTriggered = true
				}
			}

			if isStopLossTriggered {
				log.Printf("[STATE MACHINE] 🚨 Stop Loss Triggered! MidPrice %.6f (StopPrice: %.6f). Exiting.",
					midPrice, trail.StopPrice)

				// Cancel TP Limit Order synchronously to free locked balance before market exit
				if trail.TPOrderId != "" && trail.TPOrderId != "replacing..." {
					log.Printf("[STATE MACHINE] Canceling TP order %s synchronously to free balance...", trail.TPOrderId)
					_ = tm.client.CancelOrder(trail.Symbol, trail.TPOrderId)
				}

				// Cancel conditional Stop Loss Order
				if !tm.client.IsSimulated() && trail.StopOrderId != "" {
					_ = tm.client.CancelOrder(trail.Symbol, trail.StopOrderId)
				}

				// Place emergency stop market order to exit
				escapeSide := "SELL"
				if trail.Side == "SELL" {
					escapeSide = "BUY"
				}
				log.Printf("[EXIT] Symbol=%s Reason=SL | Method=runLoop (Local SL monitor) | Params=(midPrice=%.6f, stopPrice=%.6f, side=%s) | EscapeSide=%s Qty=%.4f", trail.Symbol, midPrice, trail.StopPrice, trail.Side, escapeSide, trail.Qty)

				_, err := tm.client.PlaceEmergencyStopMarket(trail.Symbol, escapeSide, trail.Qty)
				if err != nil {
					log.Printf("[STATE MACHINE] ❌ Failed to execute emergency stop market exit order for %s: %v", trail.Symbol, err)
				} else {
					log.Printf("[STATE MACHINE] ✅ Emergency stop market exit order executed successfully for %s", trail.Symbol)
				}

				delete(tm.activeTrails, parentId)
				if tm.OnStateChange != nil {
					go tm.OnStateChange()
				}
			}
		}
		tm.mu.Unlock()
	}
}

// ClearTrailsForSymbol cancels all trailing states for a symbol and returns the cleared states.
func (tm *TrailingManager) ClearTrailsForSymbol(symbol string) []*TrailState {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	var cleared []*TrailState
	for parentId, trail := range tm.activeTrails {
		if trail.Symbol == symbol {
			cleared = append(cleared, trail)
			delete(tm.activeTrails, parentId)
		}
	}
	if len(cleared) > 0 && tm.OnStateChange != nil {
		go tm.OnStateChange()
	}
	return cleared
}

// GetActiveTrails returns a copy of the active trailing positions.
func (tm *TrailingManager) GetActiveTrails() []*TrailState {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	var trails []*TrailState
	for _, trail := range tm.activeTrails {
		copyTrail := *trail
		trails = append(trails, &copyTrail)
	}
	return trails
}

// GetActiveTrailsMap returns a map copy of the active trails.
func (tm *TrailingManager) GetActiveTrailsMap() map[string]TrailState {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	m := make(map[string]TrailState)
	for k, v := range tm.activeTrails {
		m[k] = *v
	}
	return m
}

// GetActiveOrders returns a copy of the active and recent orders.
func (tm *TrailingManager) GetActiveOrders() []*OpenOrder {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	orders := make([]*OpenOrder, 0, len(tm.activeOrders))
	for _, ord := range tm.activeOrders {
		copyOrd := *ord
		orders = append(orders, &copyOrd)
	}
	return orders
}

// SnapshotEntryState returns pending parent order IDs and whether a filled position exists.
func (tm *TrailingManager) SnapshotEntryState() ([]string, bool) {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	pending := make([]string, 0)
	hasFilled := false
	for parentID, trail := range tm.activeTrails {
		if trail.Filled {
			hasFilled = true
			continue
		}
		pending = append(pending, parentID)
	}

	return pending, hasFilled
}

// RemoveTrailByParentID removes one trail by its parent order ID.
func (tm *TrailingManager) RemoveTrailByParentID(parentID string) bool {
	tm.mu.Lock()
	_, exists := tm.activeTrails[parentID]
	if exists {
		delete(tm.activeTrails, parentID)
	}
	tm.mu.Unlock()

	if exists && tm.OnStateChange != nil {
		go tm.OnStateChange()
	}

	return exists
}

// ProcessOrderUpdate processes order updates from WS or simulator and updates local tracking.
func (tm *TrailingManager) ProcessOrderUpdate(uo *exchange.OrderUpdate) {
	tm.mu.Lock()
	ord, exists := tm.activeOrders[uo.OrderId]
	if !exists {
		ord = &OpenOrder{
			ID:        uo.OrderId,
			Symbol:    uo.Symbol,
			Side:      uo.Side,
			OrderType: uo.OrderType,
			Qty:       uo.Qty,
			Price:     uo.Price,
			CreatedAt: uo.CreatedTime,
		}
		tm.activeOrders[uo.OrderId] = ord
	}
	ord.Status = uo.Status

	// Prune old closed orders if size > 50
	if len(tm.activeOrders) > 50 {
		var oldestKey string
		var oldestTime int64 = 9223372036854775807 // MaxInt64
		for k, o := range tm.activeOrders {
			if o.Status == "Filled" || o.Status == "Cancelled" || o.Status == "Rejected" || o.Status == "FILLED" || o.Status == "CANCELLED" || o.Status == "REJECTED" {
				if o.CreatedAt < oldestTime {
					oldestTime = o.CreatedAt
					oldestKey = k
				}
			}
		}
		if oldestKey != "" {
			delete(tm.activeOrders, oldestKey)
		}
	}
	tm.mu.Unlock()

	// Update trail state machine
	tm.UpdateTrailStatus(uo.OrderId, uo.Status)
}

// UpdateTrailStatus receives WebSocket updates for resting limit orders.
func (tm *TrailingManager) UpdateTrailStatus(orderId string, status string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	var foundTrail *TrailState
	var foundParentId string
	for parentId, trail := range tm.activeTrails {
		if parentId == orderId || trail.TPOrderId == orderId || trail.StopOrderId == orderId {
			foundTrail = trail
			foundParentId = parentId
			break
		}
	}

	if foundTrail == nil {
		return
	}

	// Case 1: WebSocket update is for the resting TP limit order
	if foundTrail.TPOrderId == orderId {
		if status == "Filled" || status == "FILLED" {
			log.Printf("[WS PRIVATE] TP Limit order %s filled! Target Profit achieved. Clearing trail.", orderId)
			log.Printf("[EXIT] Symbol=%s Reason=TP | Method=UpdateTrailStatus | Params=(orderId=%q, status=%q) | TPOrderId=%q Qty=%.4f", foundTrail.Symbol, orderId, status, foundTrail.TPOrderId, foundTrail.Qty)
			delete(tm.activeTrails, foundParentId)
			if tm.OnStateChange != nil {
				go tm.OnStateChange()
			}
		} else if status == "Cancelled" || status == "Rejected" || status == "CANCELLED" || status == "REJECTED" {
			log.Printf("[WS PRIVATE] TP Limit order %s was %s. Removing trail.", orderId, status)
			if foundTrail.ExitInProgress {
				return
			}
			delete(tm.activeTrails, foundParentId)
			if tm.OnStateChange != nil {
				go tm.OnStateChange()
			}
		} else {
			foundTrail.TPAmendInFlight = false
		}
		return
	}

	// Case 2: WebSocket update is for the conditional Stop Loss market order
	if foundTrail.StopOrderId == orderId {
		if status == "Filled" || status == "FILLED" {
			log.Printf("[WS PRIVATE] Stop Loss order %s filled! Stop Loss achieved. Clearing trail.", orderId)
			log.Printf("[EXIT] Symbol=%s Reason=SL | Method=UpdateTrailStatus | Params=(orderId=%q, status=%q) | StopOrderId=%q Qty=%.4f", foundTrail.Symbol, orderId, status, foundTrail.StopOrderId, foundTrail.Qty)
			delete(tm.activeTrails, foundParentId)
			if tm.OnStateChange != nil {
				go tm.OnStateChange()
			}
		} else if status == "Cancelled" || status == "Rejected" || status == "CANCELLED" || status == "REJECTED" {
			foundTrail.StopOrderId = ""
		}
		return
	}

	// Case 3: WebSocket update is for the parent (entry) order
	if status == "Filled" || status == "FILLED" {
		if !foundTrail.Filled {
			foundTrail.Filled = true
			log.Printf("[WS PRIVATE] Parent order %s filled! Activating resting Limit TP & Stop Loss.", orderId)
			if tm.OnStateChange != nil {
				go tm.OnStateChange()
			}
		}
	} else if status == "PartiallyFilled" || status == "PARTIALLY_FILLED" {
		log.Printf("[WS PRIVATE] Parent order %s is partially filled. Waiting for full fill.", orderId)
	} else if status == "Cancelled" || status == "Rejected" || status == "CANCELLED" || status == "REJECTED" {
		log.Printf("[WS PRIVATE] Parent order %s was %s. Removing trail.", orderId, status)
		delete(tm.activeTrails, foundParentId)
		if tm.OnStateChange != nil {
			go tm.OnStateChange()
		}
	}
}

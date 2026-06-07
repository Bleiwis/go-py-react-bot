package execution

import (
	"log"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/lewisbernal/trading-bot/backend-go/exchange"
	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

// TrailState tracks the state of a virtual trailing position.
type TrailState struct {
	Symbol      string
	Side        string // "BUY" or "SELL" of the parent position (TP order is opposite side)
	EntryPrice  float64
	TPOrderId   string  // ID of the TP limit order
	TPPrice     float64 // Current trailing stop trigger price
	PeakPrice   float64 // Highest price reached for Long (or lowest for Short)
	Qty         float64
	Offset      float64 // Trailing offset distance (in price units, e.g. 10.0 USDT)
	Armed       bool
	MaxGainPct  float64
	RetraceHits int
	Filled      bool
	LastChecked time.Time
}

// OpenOrder represents an active or recently-closed exchange order.
type OpenOrder struct {
	ID          string  `json:"id"`
	Symbol      string  `json:"symbol"`
	Side        string  `json:"side"`
	OrderType   string  `json:"orderType"`
	Qty         float64 `json:"quantity"`
	Price       float64 `json:"price"`
	Status      string  `json:"status"`
	CreatedAt   int64   `json:"createdAt"`
}

// TrailingManager handles active trailing state machines and Cancel/Replace loops.
type TrailingManager struct {
	client        *exchange.BybitClient
	book          *lob.OrderBook
	activeTrails  map[string]*TrailState
	activeOrders  map[string]*OpenOrder
	mu            sync.Mutex
	running       bool
	makerFeePct   float64
	takerFeePct   float64
	minNetGainPct float64
	retraceTicks  int
	OnStateChange func()
	tpPct         float64
	slPct         float64
}

// NewTrailingManager creates a new TrailingManager.
func NewTrailingManager(client *exchange.BybitClient, book *lob.OrderBook) *TrailingManager {
	makerFeePct := readPositiveFloatEnv("TRAILING_MAKER_FEE_PCT", 0.10)
	takerFeePct := readPositiveFloatEnv("TRAILING_TAKER_FEE_PCT", 0.10)
	minNetGainPct := readPositiveFloatEnv("TRAILING_MIN_NET_PROFIT_PCT", 0.05)
	retraceTicks := readPositiveIntEnv("TRAILING_RETRACE_CONFIRM_TICKS", 2)
	tpPct := readPositiveFloatEnv("TRAILING_TP_PCT", 0.80)
	slPct := readPositiveFloatEnv("TRAILING_SL_PCT", 0.80)

	return &TrailingManager{
		client:        client,
		book:          book,
		activeTrails:  make(map[string]*TrailState),
		activeOrders:  make(map[string]*OpenOrder),
		makerFeePct:   makerFeePct,
		takerFeePct:   takerFeePct,
		minNetGainPct: minNetGainPct,
		retraceTicks:  retraceTicks,
		tpPct:         tpPct,
		slPct:         slPct,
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

func (tm *TrailingManager) requiredGrossGainPct() float64 {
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
		val := v
		tm.activeTrails[k] = &val
	}
}

// AddTrail registers a new order to trail. We assume parent order is filled.
func (tm *TrailingManager) AddTrail(parentOrderId string, side string, entryPrice float64, qty float64, offset float64) {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	// Trailing stop starts on the adverse side and moves only as market moves in favor.
	var initialTP float64
	if side == "BUY" {
		initialTP = entryPrice - offset
	} else {
		initialTP = entryPrice + offset
	}

	state := &TrailState{
		Symbol:      tm.book.Symbol,
		Side:        side,
		EntryPrice:  entryPrice,
		TPOrderId:   "", // Will be placed once the parent order is confirmed filled
		TPPrice:     initialTP,
		PeakPrice:   entryPrice,
		Qty:         qty,
		Offset:      offset,
		Armed:       false,
		MaxGainPct:  0,
		RetraceHits: 0,
		Filled:      tm.client.IsSimulated(),
	}

	tm.activeTrails[parentOrderId] = state
	log.Printf("[STATE MACHINE] Initialized trailing stop: Entry=%.6f, Stop=%.6f, Offset=%.6f, RequiredGross=%.4f%% (Maker=%.4f%% + Taker=%.4f%% + MinNet=%.4f%%)",
		entryPrice, initialTP, offset, tm.requiredGrossGainPct(), tm.makerFeePct, tm.takerFeePct, tm.minNetGainPct)

	if tm.client.IsSimulated() {
		if ord, exists := tm.activeOrders[parentOrderId]; exists {
			ord.Status = "Filled"
		}
	}

	if tm.OnStateChange != nil {
		go tm.OnStateChange()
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

		bids, asks := tm.book.GetSnapshot(1)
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

			// If filled but TP Limit Order hasn't been placed yet, place it now
			if trail.TPOrderId == "" {
				var tpPrice float64
				var slPrice float64
				var tpSide string
				if trail.Side == "BUY" {
					tpPrice = trail.EntryPrice * (1.0 + tm.tpPct/100.0)
					slPrice = trail.EntryPrice * (1.0 - tm.slPct/100.0)
					tpSide = "SELL"
				} else {
					tpPrice = trail.EntryPrice * (1.0 - tm.tpPct/100.0)
					slPrice = trail.EntryPrice * (1.0 + tm.slPct/100.0)
					tpSide = "BUY"
				}

				// Enforce precision
				_, pricePrecision := tm.client.GetSymbolPrecisions(trail.Symbol)
				tpPriceStr := strconv.FormatFloat(tpPrice, 'f', pricePrecision, 64)
				tpPrice, _ = strconv.ParseFloat(tpPriceStr, 64)
				slPriceStr := strconv.FormatFloat(slPrice, 'f', pricePrecision, 64)
				slPrice, _ = strconv.ParseFloat(slPriceStr, 64)

				log.Printf("[STATE MACHINE] Placing resting TP Limit %s order at %s (StopLoss: %s) for parent order %s (Qty: %.4f)",
					tpSide, tpPriceStr, slPriceStr, parentId, trail.Qty)

				var tpOrderId string
				var placedPrice float64
				var err error

				if tm.client.IsSimulated() {
					tpOrderId, placedPrice, _, err = tm.client.PlaceOrder(tpSide, trail.Symbol, tpPrice, trail.Qty, "Limit")
				} else {
					// Live Mode: Attach Native Stop Loss to order creation
					tpOrderId, placedPrice, _, err = tm.client.PlaceOrderWithStopLoss(tpSide, trail.Symbol, tpPrice, trail.Qty, "Limit", slPrice)
				}

				if err != nil {
					log.Printf("[STATE MACHINE] Failed to place TP Limit order: %v", err)
					continue
				}
				trail.TPOrderId = tpOrderId
				trail.TPPrice = placedPrice
				if tm.OnStateChange != nil {
					go tm.OnStateChange()
				}
			}

			// Update PeakPrice & check trailing stop conditions
			if trail.Side == "BUY" {
				// Long position: PeakPrice is the maximum price reached
				if midPrice > trail.PeakPrice {
					trail.PeakPrice = midPrice
					
					// If the price moves in our favor, update the resting TP Limit order higher (Trail TP Limit)
					newTP := trail.PeakPrice * (1.0 + tm.tpPct/100.0)
					newSL := trail.PeakPrice * (1.0 - tm.slPct/100.0)
					
					// Enforce precision
					_, pricePrecision := tm.client.GetSymbolPrecisions(trail.Symbol)
					newTPStr := strconv.FormatFloat(newTP, 'f', pricePrecision, 64)
					newTP, _ = strconv.ParseFloat(newTPStr, 64)
					newSLStr := strconv.FormatFloat(newSL, 'f', pricePrecision, 64)
					newSL, _ = strconv.ParseFloat(newSLStr, 64)

					// Only replace if new TP is significantly higher (avoid rate limits)
					if !tm.client.IsSimulated() && trail.TPOrderId != "" && trail.TPOrderId != "replacing..." && newTP > trail.TPPrice + (trail.Offset * 0.5) {
						oldOrderId := trail.TPOrderId
						trail.TPOrderId = "replacing..."
						
						go func(t *TrailState, oldId string, nTP float64, nSL float64, pId string) {
							log.Printf("[STATE MACHINE] Trailing up TP for parent %s: previous TP=%.6f, new TP=%.6f. Replacing TP order.", pId, t.TPPrice, nTP)
							_ = tm.client.CancelOrder(t.Symbol, oldId)
							newId, placedP, _, err := tm.client.PlaceOrderWithStopLoss("SELL", t.Symbol, nTP, t.Qty, "Limit", nSL)
							
							tm.mu.Lock()
							defer tm.mu.Unlock()
							if currentTrail, exists := tm.activeTrails[pId]; exists {
								if err == nil {
									currentTrail.TPOrderId = newId
									currentTrail.TPPrice = placedP
								} else {
									log.Printf("[STATE MACHINE] Failed to place replacement trailing order: %v", err)
									currentTrail.TPOrderId = oldId // restore
								}
							} else {
								// Trail was deleted (emergency exit triggered). Clean up the orphaned newly created order.
								if err == nil {
									log.Printf("[STATE MACHINE] Trail was deleted during replacement. Canceling orphaned order %s.", newId)
									go tm.client.CancelOrder(t.Symbol, newId)
								}
							}
						}(trail, oldOrderId, newTP, newSL, parentId)
					}
				}

				// Check trailing exit condition (retrace from PeakPrice) or hard Stop Loss
				trailingSL := trail.PeakPrice - trail.Offset
				hardSL := trail.EntryPrice * (1.0 - tm.slPct/100.0)
				if midPrice <= trailingSL || midPrice <= hardSL {
					log.Printf("[STATE MACHINE] 🚨 Long Exit Triggered! MidPrice %.6f (TrailingSL: %.6f, HardSL: %.6f, Peak: %.6f). Exiting.",
						midPrice, trailingSL, hardSL, trail.PeakPrice)

					if !tm.client.IsSimulated() {
						go func(sym string, oldId string, qty float64) {
							if oldId != "" && oldId != "replacing..." {
								_ = tm.client.CancelOrder(sym, oldId)
							}
							_, _ = tm.client.PlaceEmergencyStopMarket(sym, "SELL", qty)
						}(trail.Symbol, trail.TPOrderId, trail.Qty)
					}

					if tm.client.IsSimulated() && trail.TPOrderId != "" && trail.TPOrderId != "replacing..." {
						if ord, exists := tm.activeOrders[trail.TPOrderId]; exists {
							ord.Status = "Filled"
						}
					}

					delete(tm.activeTrails, parentId)
					if tm.OnStateChange != nil {
						go tm.OnStateChange()
					}
				}
			} else {
				// Short position: PeakPrice is the lowest price reached
				if midPrice < trail.PeakPrice {
					trail.PeakPrice = midPrice
					
					newTP := trail.PeakPrice * (1.0 - tm.tpPct/100.0)
					newSL := trail.PeakPrice * (1.0 + tm.slPct/100.0)
					
					_, pricePrecision := tm.client.GetSymbolPrecisions(trail.Symbol)
					newTPStr := strconv.FormatFloat(newTP, 'f', pricePrecision, 64)
					newTP, _ = strconv.ParseFloat(newTPStr, 64)
					newSLStr := strconv.FormatFloat(newSL, 'f', pricePrecision, 64)
					newSL, _ = strconv.ParseFloat(newSLStr, 64)

					if !tm.client.IsSimulated() && trail.TPOrderId != "" && trail.TPOrderId != "replacing..." && newTP < trail.TPPrice - (trail.Offset * 0.5) {
						oldOrderId := trail.TPOrderId
						trail.TPOrderId = "replacing..."
						
						go func(t *TrailState, oldId string, nTP float64, nSL float64, pId string) {
							log.Printf("[STATE MACHINE] Trailing down TP for parent %s: previous TP=%.6f, new TP=%.6f. Replacing TP order.", pId, t.TPPrice, nTP)
							_ = tm.client.CancelOrder(t.Symbol, oldId)
							newId, placedP, _, err := tm.client.PlaceOrderWithStopLoss("BUY", t.Symbol, nTP, t.Qty, "Limit", nSL)
							
							tm.mu.Lock()
							defer tm.mu.Unlock()
							if currentTrail, exists := tm.activeTrails[pId]; exists {
								if err == nil {
									currentTrail.TPOrderId = newId
									currentTrail.TPPrice = placedP
								} else {
									log.Printf("[STATE MACHINE] Failed to place replacement trailing order: %v", err)
									currentTrail.TPOrderId = oldId // restore
								}
							} else {
								// Trail was deleted (emergency exit triggered). Clean up the orphaned newly created order.
								if err == nil {
									log.Printf("[STATE MACHINE] Trail was deleted during replacement. Canceling orphaned order %s.", newId)
									go tm.client.CancelOrder(t.Symbol, newId)
								}
							}
						}(trail, oldOrderId, newTP, newSL, parentId)
					}
				}

				trailingSL := trail.PeakPrice + trail.Offset
				hardSL := trail.EntryPrice * (1.0 + tm.slPct/100.0)
				if midPrice >= trailingSL || midPrice >= hardSL {
					log.Printf("[STATE MACHINE] 🚨 Short Exit Triggered! MidPrice %.6f (TrailingSL: %.6f, HardSL: %.6f, Peak: %.6f). Exiting.",
						midPrice, trailingSL, hardSL, trail.PeakPrice)

					if !tm.client.IsSimulated() {
						go func(sym string, oldId string, qty float64) {
							if oldId != "" && oldId != "replacing..." {
								_ = tm.client.CancelOrder(sym, oldId)
							}
							_, _ = tm.client.PlaceEmergencyStopMarket(sym, "BUY", qty)
						}(trail.Symbol, trail.TPOrderId, trail.Qty)
					}

					if tm.client.IsSimulated() && trail.TPOrderId != "" && trail.TPOrderId != "replacing..." {
						if ord, exists := tm.activeOrders[trail.TPOrderId]; exists {
							ord.Status = "Filled"
						}
					}

					delete(tm.activeTrails, parentId)
					if tm.OnStateChange != nil {
						go tm.OnStateChange()
					}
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
		if parentId == orderId || trail.TPOrderId == orderId {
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
			delete(tm.activeTrails, foundParentId)
			if tm.OnStateChange != nil {
				go tm.OnStateChange()
			}
		} else if status == "Cancelled" || status == "Rejected" || status == "CANCELLED" || status == "REJECTED" {
			log.Printf("[WS PRIVATE] TP Limit order %s was %s. Removing trail.", orderId, status)
			delete(tm.activeTrails, foundParentId)
			if tm.OnStateChange != nil {
				go tm.OnStateChange()
			}
		}
		return
	}

	// Case 2: WebSocket update is for the parent (entry) order
	if status == "Filled" || status == "FILLED" {
		if !foundTrail.Filled {
			foundTrail.Filled = true
			log.Printf("[WS PRIVATE] Parent order %s filled! Activating resting Limit TP & Stop Loss.", orderId)
			if tm.OnStateChange != nil {
				go tm.OnStateChange()
			}
		}
	} else if status == "Cancelled" || status == "Rejected" || status == "CANCELLED" || status == "REJECTED" {
		log.Printf("[WS PRIVATE] Parent order %s was %s. Removing trail.", orderId, status)
		delete(tm.activeTrails, foundParentId)
		if tm.OnStateChange != nil {
			go tm.OnStateChange()
		}
	}
}

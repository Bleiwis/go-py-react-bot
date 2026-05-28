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
}

// TrailingManager handles active trailing state machines and Cancel/Replace loops.
type TrailingManager struct {
	client        *exchange.BybitClient
	book          *lob.OrderBook
	activeTrails  map[string]*TrailState
	mu            sync.Mutex
	running       bool
	makerFeePct   float64
	takerFeePct   float64
	minNetGainPct float64
	retraceTicks  int
	OnStateChange func()
}

// NewTrailingManager creates a new TrailingManager.
func NewTrailingManager(client *exchange.BybitClient, book *lob.OrderBook) *TrailingManager {
	makerFeePct := readPositiveFloatEnv("TRAILING_MAKER_FEE_PCT", 0.10)
	takerFeePct := readPositiveFloatEnv("TRAILING_TAKER_FEE_PCT", 0.10)
	minNetGainPct := readPositiveFloatEnv("TRAILING_MIN_NET_PROFIT_PCT", 0.05)
	retraceTicks := readPositiveIntEnv("TRAILING_RETRACE_CONFIRM_TICKS", 2)

	return &TrailingManager{
		client:        client,
		book:          book,
		activeTrails:  make(map[string]*TrailState),
		makerFeePct:   makerFeePct,
		takerFeePct:   takerFeePct,
		minNetGainPct: minNetGainPct,
		retraceTicks:  retraceTicks,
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

	tpOrderId := "tp_" + parentOrderId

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
		TPOrderId:   tpOrderId,
		TPPrice:     initialTP,
		PeakPrice:   entryPrice,
		Qty:         qty,
		Offset:      offset,
		Armed:       false,
		MaxGainPct:  0,
		RetraceHits: 0,
	}

	tm.activeTrails[parentOrderId] = state
	log.Printf("[STATE MACHINE] Initialized trailing stop: Entry=%.6f, Stop=%.6f, Offset=%.6f, RequiredGross=%.4f%% (Maker=%.4f%% + Taker=%.4f%% + MinNet=%.4f%%)",
		entryPrice, initialTP, offset, tm.requiredGrossGainPct(), tm.makerFeePct, tm.takerFeePct, tm.minNetGainPct)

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
			requiredGross := tm.requiredGrossGainPct()

			if trail.Side == "BUY" {
				if midPrice > trail.PeakPrice {
					trail.PeakPrice = midPrice
					newStop := midPrice - trail.Offset
					if newStop > trail.TPPrice {
						log.Printf("[STATE MACHINE] Long peak %.6f: moving trailing stop %s from %.6f to %.6f",
							midPrice, trail.TPOrderId, trail.TPPrice, newStop)
						err := tm.client.AmendOrder(trail.TPOrderId, trail.Symbol, newStop, trail.Qty)
						if err != nil {
							log.Printf("[STATE MACHINE] Cancel/Replace failed: %v", err)
						} else {
							trail.TPPrice = newStop
							if tm.OnStateChange != nil {
								go tm.OnStateChange()
							}
						}
					}
				}

				maxGain := grossGainPct("BUY", trail.EntryPrice, trail.PeakPrice)
				if maxGain > trail.MaxGainPct {
					trail.MaxGainPct = maxGain
				}
				if !trail.Armed && trail.MaxGainPct >= requiredGross {
					trail.Armed = true
					log.Printf("[STATE MACHINE] Long trail armed for %s after max gain %.4f%% reached required %.4f%%",
						parentId, trail.MaxGainPct, requiredGross)
				}

				if !trail.Armed {
					trail.RetraceHits = 0
					continue
				}

				if currentBid <= trail.TPPrice {
					trail.RetraceHits++
				} else {
					trail.RetraceHits = 0
					continue
				}

				if trail.RetraceHits < tm.retraceTicks {
					continue
				}

				netGain := grossGainPct("BUY", trail.EntryPrice, currentBid) - tm.makerFeePct - tm.takerFeePct
				if netGain <= tm.minNetGainPct {
					log.Printf("[STATE MACHINE] Long retrace detected for %s but net gain %.4f%% <= min %.4f%%. Holding.",
						parentId, netGain, tm.minNetGainPct)
					trail.RetraceHits = 0
					continue
				}

				log.Printf("[STATE MACHINE] Long trailing exit %s @ %.6f | Gross=%.4f%% Net=%.4f%% (fees %.4f%%)",
					parentId, currentBid, grossGainPct("BUY", trail.EntryPrice, currentBid), netGain, tm.makerFeePct+tm.takerFeePct)
				delete(tm.activeTrails, parentId)
				if tm.OnStateChange != nil {
					go tm.OnStateChange()
				}
				continue
			}

			if midPrice < trail.PeakPrice {
				trail.PeakPrice = midPrice
				newStop := midPrice + trail.Offset
				if newStop < trail.TPPrice {
					log.Printf("[STATE MACHINE] Short peak %.6f: moving trailing stop %s from %.6f to %.6f",
						midPrice, trail.TPOrderId, trail.TPPrice, newStop)
					err := tm.client.AmendOrder(trail.TPOrderId, trail.Symbol, newStop, trail.Qty)
					if err != nil {
						log.Printf("[STATE MACHINE] Cancel/Replace failed: %v", err)
					} else {
						trail.TPPrice = newStop
						if tm.OnStateChange != nil {
							go tm.OnStateChange()
						}
					}
				}
			}

			maxGain := grossGainPct("SELL", trail.EntryPrice, trail.PeakPrice)
			if maxGain > trail.MaxGainPct {
				trail.MaxGainPct = maxGain
			}
			if !trail.Armed && trail.MaxGainPct >= requiredGross {
				trail.Armed = true
				log.Printf("[STATE MACHINE] Short trail armed for %s after max gain %.4f%% reached required %.4f%%",
					parentId, trail.MaxGainPct, requiredGross)
			}

			if !trail.Armed {
				trail.RetraceHits = 0
				continue
			}

			if currentAsk >= trail.TPPrice {
				trail.RetraceHits++
			} else {
				trail.RetraceHits = 0
				continue
			}

			if trail.RetraceHits < tm.retraceTicks {
				continue
			}

			netGain := grossGainPct("SELL", trail.EntryPrice, currentAsk) - tm.makerFeePct - tm.takerFeePct
			if netGain <= tm.minNetGainPct {
				log.Printf("[STATE MACHINE] Short retrace detected for %s but net gain %.4f%% <= min %.4f%%. Holding.",
					parentId, netGain, tm.minNetGainPct)
				trail.RetraceHits = 0
				continue
			}

			log.Printf("[STATE MACHINE] Short trailing exit %s @ %.6f | Gross=%.4f%% Net=%.4f%% (fees %.4f%%)",
				parentId, currentAsk, grossGainPct("SELL", trail.EntryPrice, currentAsk), netGain, tm.makerFeePct+tm.takerFeePct)
			delete(tm.activeTrails, parentId)
			if tm.OnStateChange != nil {
				go tm.OnStateChange()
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

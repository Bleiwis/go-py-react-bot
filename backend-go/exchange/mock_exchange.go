package exchange

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

// MockExchange simulates a local Bybit exchange for testing Post-Only order rejection.
// It intercepts /v5/order/create requests and validates them against the live LOB state.
type MockExchange struct {
	book   *lob.OrderBook
	port   string
	server *http.Server

	// Stats for test assertions
	mu              sync.Mutex
	TotalReceived   int
	TotalAccepted   int
	TotalRejected   int
	RejectionLog    []string
}

// NewMockExchange creates a new mock exchange bound to the given LOB and port.
func NewMockExchange(book *lob.OrderBook, port string) *MockExchange {
	return &MockExchange{
		book: book,
		port: port,
	}
}

// orderCreateRequest represents the JSON body of a Bybit V5 order creation request.
type orderCreateRequest struct {
	Category    string `json:"category"`
	Symbol      string `json:"symbol"`
	Side        string `json:"side"`
	OrderType   string `json:"orderType"`
	Qty         string `json:"qty"`
	Price       string `json:"price"`
	TimeInForce string `json:"timeInForce"`
	ReduceOnly  bool   `json:"reduceOnly"`
}

// bybitResponse mimics the Bybit V5 API response structure.
type bybitResponse struct {
	RetCode int                    `json:"retCode"`
	RetMsg  string                 `json:"retMsg"`
	Result  map[string]interface{} `json:"result"`
	Time    int64                  `json:"time"`
}

// Start launches the mock exchange HTTP server in a goroutine.
func (m *MockExchange) Start() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/v5/order/create", m.handleOrderCreate)
	mux.HandleFunc("/v5/order/amend", m.handleOrderAmend)
	mux.HandleFunc("/v5/order/cancel-all", m.handleCancelAll)
	// Health check
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})

	m.server = &http.Server{
		Addr:    m.port,
		Handler: mux,
	}

	go func() {
		log.Printf("🏦 Mock Exchange starting on %s", m.port)
		if err := m.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("Mock Exchange server error: %v", err)
		}
	}()

	// Wait for server to be ready
	time.Sleep(100 * time.Millisecond)
	return nil
}

// Stop shuts down the mock exchange server.
func (m *MockExchange) Stop() {
	if m.server != nil {
		m.server.Close()
	}
}

// handleOrderCreate validates incoming order requests.
// Key rule: If timeInForce is "PostOnly" and the order would cross the spread,
// reject it with retCode 110007 — exactly as Bybit would.
func (m *MockExchange) handleOrderCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req orderCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondJSON(w, bybitResponse{
			RetCode: 10001,
			RetMsg:  "Invalid request body",
			Time:    time.Now().UnixMilli(),
		})
		return
	}

	m.mu.Lock()
	m.TotalReceived++
	m.mu.Unlock()

	// Get current LOB state
	bids, asks := m.book.GetSnapshot(1)

	if len(bids) == 0 || len(asks) == 0 {
		// Book is empty — accept unconditionally
		m.acceptOrder(w, req)
		return
	}

	bestBid := bids[0].Price
	bestAsk := asks[0].Price

	// Parse order price
	var orderPrice float64
	fmt.Sscanf(req.Price, "%f", &orderPrice)

	// ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
	// POST-ONLY REJECTION LOGIC
	// Bybit rejects PostOnly orders that would immediately match (cross the spread)
	// ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
	isPostOnly := req.TimeInForce == "PostOnly"

	if isPostOnly {
		crossesSpread := false

		if (req.Side == "Buy" || req.Side == "BUY") && orderPrice >= bestAsk {
			crossesSpread = true
		}
		if (req.Side == "Sell" || req.Side == "SELL") && orderPrice <= bestBid {
			crossesSpread = true
		}

		if crossesSpread {
			// Reject — matches Bybit error code 110007
			m.mu.Lock()
			m.TotalRejected++
			msg := fmt.Sprintf("REJECTED PostOnly %s %s @ %.4f (bestBid=%.4f, bestAsk=%.4f) — would execute as Taker",
				req.Side, req.Symbol, orderPrice, bestBid, bestAsk)
			m.RejectionLog = append(m.RejectionLog, msg)
			m.mu.Unlock()

			log.Printf("🚫 %s", msg)
			respondJSON(w, bybitResponse{
				RetCode: 110007,
				RetMsg:  "ab not enough for new order, post only order will be cancelled (ErrPostOnlyWillTakeLiquidity)",
				Result:  map[string]interface{}{},
				Time:    time.Now().UnixMilli(),
			})
			return
		}
	}

	// Non-PostOnly aggressive orders would also be flagged, but we accept them
	// since the enforcement is on the PostOnly constraint.
	m.acceptOrder(w, req)
}

func (m *MockExchange) acceptOrder(w http.ResponseWriter, req orderCreateRequest) {
	orderId := fmt.Sprintf("mock_%d", time.Now().UnixNano())

	m.mu.Lock()
	m.TotalAccepted++
	m.mu.Unlock()

	log.Printf("✅ ACCEPTED %s %s %s @ %s (qty: %s, TIF: %s) [ID: %s]",
		req.OrderType, req.Side, req.Symbol, req.Price, req.Qty, req.TimeInForce, orderId)

	respondJSON(w, bybitResponse{
		RetCode: 0,
		RetMsg:  "OK",
		Result: map[string]interface{}{
			"orderId":     orderId,
			"orderLinkId": "",
		},
		Time: time.Now().UnixMilli(),
	})
}

func (m *MockExchange) handleOrderAmend(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, bybitResponse{
		RetCode: 0,
		RetMsg:  "OK",
		Result:  map[string]interface{}{},
		Time:    time.Now().UnixMilli(),
	})
}

func (m *MockExchange) handleCancelAll(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, bybitResponse{
		RetCode: 0,
		RetMsg:  "OK",
		Result:  map[string]interface{}{},
		Time:    time.Now().UnixMilli(),
	})
}

func respondJSON(w http.ResponseWriter, resp bybitResponse) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// GetStats returns a snapshot of the mock exchange statistics.
func (m *MockExchange) GetStats() (received, accepted, rejected int, rejections []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.TotalReceived, m.TotalAccepted, m.TotalRejected, m.RejectionLog
}

package web

import (
	"encoding/json"
	"log"
	"net/http"
	"sync"

	"github.com/gorilla/websocket"
	"github.com/lewisbernal/trading-bot/backend-go/exchange"
)

// TelemetryPayload holds the real-time data structure sent to the frontend.
type TelemetryPayload struct {
	Bids            [][2]float64           `json:"bids"` // [price, quantity]
	Asks            [][2]float64           `json:"asks"` // [price, quantity]
	TimestampNs     uint64                 `json:"timestampNs,omitempty"`
	Symbol          string                 `json:"symbol"`
	HasPosition     bool                   `json:"hasPosition"`
	PositionSide    string                 `json:"positionSide"`
	PositionEntry   float64                `json:"positionEntry"`
	PositionQty     float64                `json:"positionQty"`
	TPPrice         float64                `json:"tpPrice"`
	PeakPrice       float64                `json:"peakPrice"`
	Logs            []string               `json:"logs"`
	IsSimulated     bool                   `json:"isSimulated"`
	IsStopped       bool                   `json:"isStopped"`
	RiskThreshold   float64                `json:"riskThreshold"`
	Capital         float64                `json:"capital"`
	BacktestDone    bool                   `json:"backtestDone,omitempty"`
	BacktestSummary map[string]interface{} `json:"backtestSummary,omitempty"`
	LastFill        *FillEventPayload      `json:"lastFill,omitempty"`
}

// FillEventPayload carries the latest executed fill for UI trade rendering.
type FillEventPayload struct {
	OrderID     string  `json:"orderId"`
	Symbol      string  `json:"symbol"`
	Side        string  `json:"side"`
	Price       float64 `json:"price"`
	Quantity    float64 `json:"quantity"`
	TimestampNs uint64  `json:"timestampNs"`
}

// ConfigUpdate holds the struct received from the UI to update parameters.
type ConfigUpdate struct {
	IsSimulated   *bool    `json:"isSimulated,omitempty"`
	IsStopped     *bool    `json:"isStopped,omitempty"`
	RiskThreshold *float64 `json:"riskThreshold,omitempty"`
	Symbol        *string  `json:"symbol,omitempty"`
	Capital       *float64 `json:"capital,omitempty"`
}

// WebHub maintains the set of active clients and handles broadcasts.
type WebHub struct {
	clients    map[*websocket.Conn]bool
	register   chan *websocket.Conn
	unregister chan *websocket.Conn
	mu         sync.Mutex
	upgrader   websocket.Upgrader

	// Global Config References
	isSimulated   bool
	isStopped     bool
	riskThreshold float64
	symbol        string
	capital       float64

	// Bybit client for REST endpoints
	BybitClient *exchange.BybitClient

	// Callback for config adjustments
	OnConfigChange func(isSimulated bool, isStopped bool, threshold float64, symbol string, capital float64)

	// Backtest summary propagated from Python client.
	backtestDone    bool
	backtestSummary map[string]interface{}
}

// NewWebHub creates a new WebSocket hub.
func NewWebHub() *WebHub {
	return &WebHub{
		clients:    make(map[*websocket.Conn]bool),
		register:   make(chan *websocket.Conn),
		unregister: make(chan *websocket.Conn),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  1024,
			WriteBufferSize: 1024,
			CheckOrigin: func(r *http.Request) bool {
				return true // Allow all origins for local dev
			},
		},
		isSimulated:   true,
		isStopped:     false,
		riskThreshold: 2.5,
		symbol:        "BTCUSDT",
		capital:       100.0,
		BybitClient:   nil,
	}
}

// Start launches the hub event loop in a goroutine.
func (h *WebHub) Start() {
	go func() {
		for {
			select {
			case client := <-h.register:
				h.mu.Lock()
				h.clients[client] = true
				h.mu.Unlock()
			case client := <-h.unregister:
				h.mu.Lock()
				if _, ok := h.clients[client]; ok {
					delete(h.clients, client)
					client.Close()
				}
				h.mu.Unlock()
			}
		}
	}()
}

// UpdateConfig applies configuration changes and triggers callback.
func (h *WebHub) UpdateConfig(isSimulated, isStopped bool, threshold float64, symbol string, capital float64) {
	h.mu.Lock()
	h.isSimulated = isSimulated
	h.isStopped = isStopped
	h.riskThreshold = threshold
	h.symbol = symbol
	h.capital = capital
	h.mu.Unlock()

	if h.OnConfigChange != nil {
		h.OnConfigChange(isSimulated, isStopped, threshold, symbol, capital)
	}
}

// GetRiskThreshold returns the current risk threshold in a thread-safe way.
func (h *WebHub) GetRiskThreshold() float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.riskThreshold
}

// UpdateBacktestSummary stores backtest final metrics to include in subsequent broadcasts.
func (h *WebHub) UpdateBacktestSummary(summary map[string]interface{}) {
	h.mu.Lock()
	h.backtestSummary = summary
	h.backtestDone = true
	h.mu.Unlock()
}

// Broadcast sends telemetry payload to all connected clients.
func (h *WebHub) Broadcast(payload *TelemetryPayload) {
	h.mu.Lock()
	defer h.mu.Unlock()

	// Fill config settings in the broadcast payload
	payload.IsSimulated = h.isSimulated
	payload.IsStopped = h.isStopped
	payload.RiskThreshold = h.riskThreshold
	payload.Capital = h.capital
	payload.Symbol = h.symbol
	payload.BacktestDone = h.backtestDone
	payload.BacktestSummary = h.backtestSummary

	jsonBytes, err := json.Marshal(payload)
	if err != nil {
		return
	}

	for client := range h.clients {
		err := client.WriteMessage(websocket.TextMessage, jsonBytes)
		if err != nil {
			log.Printf("WebSocket broadcast error: %v", err)
			client.Close()
			delete(h.clients, client)
		}
	}
}

// HandleWS upgrades HTTP connection and registers client.
func (h *WebHub) HandleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("WS Upgrade error: %v", err)
		return
	}
	h.register <- conn
}

// StartServer starts the HTTP REST and static file hosting.
func StartServer(hub *WebHub, staticPath string) {
	// Serve React compiled assets
	fileServer := http.FileServer(http.Dir(staticPath))
	http.Handle("/", fileServer)

	// WebSocket Endpoint
	http.HandleFunc("/ws", hub.HandleWS)

	// Config Rest API
	http.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}

		var update ConfigUpdate
		err := json.NewDecoder(r.Body).Decode(&update)
		if err != nil {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}

		hub.mu.Lock()
		sim := hub.isSimulated
		stop := hub.isStopped
		thresh := hub.riskThreshold
		sym := hub.symbol
		capVal := hub.capital
		hub.mu.Unlock()

		if update.IsSimulated != nil {
			sim = *update.IsSimulated
		}
		if update.IsStopped != nil {
			stop = *update.IsStopped
		}
		if update.RiskThreshold != nil {
			thresh = *update.RiskThreshold
		}
		if update.Symbol != nil {
			sym = *update.Symbol
		}
		if update.Capital != nil {
			capVal = *update.Capital
		}

		hub.UpdateConfig(sim, stop, thresh, sym, capVal)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	// Backtest summary endpoint (used by strategy-python test client at EOF).
	http.HandleFunc("/api/backtest/summary", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}

		var summary map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&summary); err != nil {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}

		hub.UpdateBacktestSummary(summary)
		hub.Broadcast(&TelemetryPayload{})

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	// --- LIVE TRADING ENDPOINTS ---
	// These require BybitClient reference. Use global for now (refactor as needed).
	bybitClient := hub.BybitClient

	http.HandleFunc("/api/balance", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if bybitClient == nil {
			http.Error(w, "Bybit client unavailable", http.StatusInternalServerError)
			return
		}
		balance, err := bybitClient.GetSpotBalance()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(balance)
	})

	http.HandleFunc("/api/order", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if bybitClient == nil {
			http.Error(w, "Bybit client unavailable", http.StatusInternalServerError)
			return
		}
		var req struct {
			Side   string  `json:"side"`
			Symbol string  `json:"symbol"`
			Price  float64 `json:"price"`
			Qty    float64 `json:"qty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}
		orderId, price, _, err := bybitClient.PlaceOrder(req.Side, req.Symbol, req.Price, req.Qty)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"orderId": orderId,
			"price":   price,
		})
	})

	log.Printf("Web Dashboard Server listening on http://localhost:8080...")
	if err := http.ListenAndServe(":8080", nil); err != nil {
		log.Fatalf("Web Server failed to start: %v", err)
	}
}

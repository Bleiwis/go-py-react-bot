package web

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lewisbernal/trading-bot/backend-go/botmanager"
	"github.com/lewisbernal/trading-bot/backend-go/exchange"
)

// FillEventPayload carries the latest executed fill for UI trade rendering.
type FillEventPayload struct {
	OrderID     string  `json:"orderId"`
	Symbol      string  `json:"symbol"`
	Side        string  `json:"side"`
	Price       float64 `json:"price"`
	Quantity    float64 `json:"quantity"`
	TimestampNs uint64  `json:"timestampNs"`
}

// MultiTelemetryPayload is the WebSocket payload containing all bots' telemetry.
type MultiTelemetryPayload struct {
	Bots            map[string]*botmanager.BotTelemetry `json:"bots"`
	Balances        map[string]float64                  `json:"balances,omitempty"`
	IsSimulated     bool                                `json:"isSimulated"`
	IsStopped       bool                                `json:"isStopped"`
	Logs            []string                            `json:"logs"`
	BybitLatencyMs  int64                               `json:"bybitLatencyMs"`
	GrpcLatencyMs   int64                               `json:"grpcLatencyMs"`
	GoCpu           float64                             `json:"goCpu"`
	GoMem           float64                             `json:"goMem"`
	PyCpu           float64                             `json:"pyCpu"`
	PyMem           float64                             `json:"pyMem"`
	BacktestDone    bool                                `json:"backtestDone,omitempty"`
	BacktestSummary map[string]interface{}              `json:"backtestSummary,omitempty"`
	LastFill        *FillEventPayload                   `json:"lastFill,omitempty"`
}

// ConfigUpdate holds the struct received from the UI to update global parameters.
type ConfigUpdate struct {
	IsSimulated *bool `json:"isSimulated,omitempty"`
	IsStopped   *bool `json:"isStopped,omitempty"`
}

// BotConfigUpdate holds the struct received from the UI to update per-bot parameters.
type BotConfigUpdate struct {
	Capital         *float64 `json:"capital,omitempty"`
	WallSensitivity *float64 `json:"wallSensitivity,omitempty"`
	StdThreshold    *float64 `json:"stdThreshold,omitempty"`
	RiskThreshold   *float64 `json:"riskThreshold,omitempty"`
	IsActive        *bool    `json:"isActive,omitempty"`
}

// WebHub maintains the set of active clients and handles broadcasts.
type WebHub struct {
	clients    map[*websocket.Conn]bool
	register   chan *websocket.Conn
	unregister chan *websocket.Conn
	mu         sync.Mutex
	upgrader   websocket.Upgrader

	// Global Config
	isSimulated bool
	isStopped   bool

	// Bybit client for REST endpoints
	BybitClient *exchange.BybitClient

	// Callback for global config adjustments
	OnGlobalConfigChange func(isSimulated bool, isStopped bool)

	// Callback for per-bot config adjustments
	OnBotConfigChange func(symbol string, config botmanager.BotConfig)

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
		isSimulated: true,
		isStopped:   false,
		BybitClient: nil,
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

// UpdateGlobalConfig applies global configuration changes.
func (h *WebHub) UpdateGlobalConfig(isSimulated, isStopped bool) {
	h.mu.Lock()
	h.isSimulated = false
	h.isStopped = isStopped
	h.mu.Unlock()

	if h.OnGlobalConfigChange != nil {
		h.OnGlobalConfigChange(false, isStopped)
	}
}

// GetIsSimulated returns the current simulation mode.
func (h *WebHub) GetIsSimulated() bool {
	return false
}

// GetIsStopped returns the current stopped state.
func (h *WebHub) GetIsStopped() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.isStopped
}

// UpdateBacktestSummary stores backtest final metrics to include in subsequent broadcasts.
func (h *WebHub) UpdateBacktestSummary(summary map[string]interface{}) {
	h.mu.Lock()
	h.backtestSummary = summary
	h.backtestDone = true
	h.mu.Unlock()
}

// BroadcastMulti sends multi-bot telemetry payload to all connected clients.
func (h *WebHub) BroadcastMulti(payload *MultiTelemetryPayload) {
	h.mu.Lock()
	payload.IsSimulated = h.isSimulated
	payload.IsStopped = h.isStopped
	payload.BacktestDone = h.backtestDone
	payload.BacktestSummary = h.backtestSummary

	clients := make([]*websocket.Conn, 0, len(h.clients))
	for client := range h.clients {
		clients = append(clients, client)
	}
	h.mu.Unlock()

	jsonBytes, err := json.Marshal(payload)
	if err != nil {
		return
	}

	var failed []*websocket.Conn
	for _, client := range clients {
		_ = client.SetWriteDeadline(time.Now().Add(20 * time.Millisecond))
		err := client.WriteMessage(websocket.TextMessage, jsonBytes)
		_ = client.SetWriteDeadline(time.Time{})
		if err != nil {
			log.Printf("WebSocket broadcast error: %v", err)
			failed = append(failed, client)
		}
	}

	if len(failed) > 0 {
		h.mu.Lock()
		for _, client := range failed {
			if _, ok := h.clients[client]; ok {
				client.Close()
				delete(h.clients, client)
			}
		}
		h.mu.Unlock()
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
func StartServer(hub *WebHub, botMgr *botmanager.BotManager, staticPath string) {
	// Serve React compiled assets
	fileServer := http.FileServer(http.Dir(staticPath))
	http.Handle("/", fileServer)

	// WebSocket Endpoint
	http.HandleFunc("/ws", hub.HandleWS)

	// --- Symbols API ---
	http.HandleFunc("/api/symbols", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		symbols, err := fetchBybitSpotSymbols()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(symbols)
	})

	// --- Global Config API ---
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
		hub.mu.Unlock()

		if update.IsSimulated != nil {
			sim = *update.IsSimulated
		}
		if update.IsStopped != nil {
			stop = *update.IsStopped
		}

		hub.UpdateGlobalConfig(sim, stop)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	// --- Bot CRUD API ---

	// GET /api/bots — List all bots
	// POST /api/bots — Add a new bot
	http.HandleFunc("/api/bots/", func(w http.ResponseWriter, r *http.Request) {
		// Check if this is a sub-path request like /api/bots/BTCUSDT/...
		subPath := strings.TrimPrefix(r.URL.Path, "/api/bots")
		if subPath != "" && subPath != "/" {
			handleBotSubRoutes(w, r, subPath, hub, botMgr)
			return
		}

		switch r.Method {
		case http.MethodGet:
			summaries := botMgr.ListBots()
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(summaries)

		case http.MethodPost:
			var req struct {
				Symbol  string  `json:"symbol"`
				Capital float64 `json:"capital"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "Bad Request", http.StatusBadRequest)
				return
			}
			if req.Symbol == "" {
				http.Error(w, "symbol is required", http.StatusBadRequest)
				return
			}
			req.Symbol = strings.ToUpper(req.Symbol)

			config := botmanager.DefaultBotConfig()
			if req.Capital > 0 {
				config.Capital = req.Capital
			}

			if err := botMgr.AddBot(req.Symbol, config); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]string{"status": "created", "symbol": req.Symbol})

		default:
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		}
	})

	// Backtest summary endpoint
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
		hub.BroadcastMulti(&MultiTelemetryPayload{})
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	// --- LIVE TRADING ENDPOINTS ---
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
		orderId, price, _, err := bybitClient.PlaceOrder(req.Side, req.Symbol, req.Price, req.Qty, "Limit")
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

// handleBotSubRoutes handles requests like /api/bots/BTCUSDT/config, /api/bots/BTCUSDT/toggle, DELETE /api/bots/BTCUSDT
func handleBotSubRoutes(w http.ResponseWriter, r *http.Request, subPath string, hub *WebHub, botMgr *botmanager.BotManager) {
	// subPath is like "/BTCUSDT" or "/BTCUSDT/config" or "/BTCUSDT/toggle"
	parts := strings.Split(strings.TrimPrefix(subPath, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, "symbol required", http.StatusBadRequest)
		return
	}

	symbol := strings.ToUpper(parts[0])
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}

	switch {
	// DELETE /api/bots/BTCUSDT — Remove a bot
	case r.Method == http.MethodDelete && action == "":
		if err := botMgr.RemoveBot(symbol); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "removed", "symbol": symbol})

	// POST /api/bots/BTCUSDT/config — Update per-bot config
	case r.Method == http.MethodPost && action == "config":
		var update BotConfigUpdate
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}

		currentConfig, exists := botMgr.GetBotConfig(symbol)
		if !exists {
			http.Error(w, "bot not found", http.StatusNotFound)
			return
		}

		if update.Capital != nil {
			currentConfig.Capital = *update.Capital
		}
		if update.WallSensitivity != nil {
			currentConfig.WallSensitivity = *update.WallSensitivity
		}
		if update.StdThreshold != nil {
			currentConfig.StdThreshold = *update.StdThreshold
		}
		if update.RiskThreshold != nil {
			currentConfig.RiskThreshold = *update.RiskThreshold
		}
		if update.IsActive != nil {
			currentConfig.IsActive = *update.IsActive
		}

		if err := botMgr.UpdateBotConfig(symbol, currentConfig); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		// Notify gRPC subscribers of config change
		if hub.OnBotConfigChange != nil {
			hub.OnBotConfigChange(symbol, currentConfig)
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "updated", "symbol": symbol})

	// POST /api/bots/BTCUSDT/toggle — Toggle trading on/off
	case r.Method == http.MethodPost && action == "toggle":
		currentConfig, exists := botMgr.GetBotConfig(symbol)
		if !exists {
			http.Error(w, "bot not found", http.StatusNotFound)
			return
		}
		newActive := !currentConfig.IsActive
		if err := botMgr.SetBotActive(symbol, newActive); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "toggled", "symbol": symbol, "isActive": newActive})

	// POST /api/bots/BTCUSDT/stop — Emergency stop for this bot
	case r.Method == http.MethodPost && action == "stop":
		if err := botMgr.EmergencyStopBot(symbol, "UI_STOP"); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "emergency_stopped", "symbol": symbol})

	default:
		http.Error(w, "Not Found", http.StatusNotFound)
	}
}

var (
	cachedSymbols []string
	symbolsMu     sync.Mutex
)

func fetchBybitSpotSymbols() ([]string, error) {
	symbolsMu.Lock()
	defer symbolsMu.Unlock()

	if len(cachedSymbols) > 0 {
		return cachedSymbols, nil
	}

	client := &http.Client{
		Timeout: 5 * http.DefaultClient.Timeout,
	}
	resp, err := client.Get("https://api.bybit.com/v5/market/instruments-info?category=spot")
	if err != nil {
		log.Printf("Warning: Failed to fetch symbols from Bybit, using fallbacks: %v", err)
		return getFallbackSymbols(), nil
	}
	defer resp.Body.Close()

	var result struct {
		RetCode int `json:"retCode"`
		Result  struct {
			List []struct {
				Symbol string `json:"symbol"`
				Status string `json:"status"`
			} `json:"list"`
		} `json:"result"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		log.Printf("Warning: Failed to decode symbols from Bybit, using fallbacks: %v", err)
		return getFallbackSymbols(), nil
	}

	var symbols []string
	for _, item := range result.Result.List {
		if item.Status == "Trading" {
			symbols = append(symbols, item.Symbol)
		}
	}

	if len(symbols) == 0 {
		return getFallbackSymbols(), nil
	}

	cachedSymbols = symbols
	return symbols, nil
}

func getFallbackSymbols() []string {
	return []string{
		"BTCUSDT", "ETHUSDT", "AVNTUSDT", "SOLUSDT", "XRPUSDT",
		"ADAUSDT", "DOTUSDT", "DOGEUSDT", "SHIBUSDT", "LTCUSDT",
		"NEARUSDT", "LINKUSDT", "UNIUSDT", "AVAXUSDT", "TRXUSDT",
	}
}

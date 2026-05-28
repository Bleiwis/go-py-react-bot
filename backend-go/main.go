package main

import (
	"fmt"
	"log"
	"net"
	"os"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/joho/godotenv"
	"github.com/lewisbernal/trading-bot/backend-go/exchange"
	"github.com/lewisbernal/trading-bot/backend-go/execution"
	tradingServer "github.com/lewisbernal/trading-bot/backend-go/grpc"
	pb "github.com/lewisbernal/trading-bot/backend-go/grpc/trading"
	"github.com/lewisbernal/trading-bot/backend-go/lob"
	"github.com/lewisbernal/trading-bot/backend-go/web"
)

// Global logging buffer to pipe to Web UI
var (
	logBuffer []string
	logMu     sync.Mutex
)

// LogEvent console logs and pushes to WebSocket buffer.
func LogEvent(format string, v ...interface{}) {
	msg := fmt.Sprintf(format, v...)
	log.Println(msg)

	logMu.Lock()
	logBuffer = append(logBuffer, time.Now().Format("15:04:05")+" "+msg)
	if len(logBuffer) > 40 {
		logBuffer = logBuffer[1:]
	}
	logMu.Unlock()
}

func main() {
	// Load environment variables from parent folder's .env file
	if err := godotenv.Load("../.env"); err != nil {
		LogEvent("Warning: .env file not found or failed to load: %v", err)
	} else {
		LogEvent("Successfully loaded API credentials from .env file")
	}

	symbol := "BTCUSDT"
	dryRun := os.Getenv("DRY_RUN") == "true"
	if dryRun {
		symbol = "AVNTUSDT"
	}

	stateFilePath := "backend-state.json"
	savedState, err := execution.LoadBackendState(stateFilePath)
	if err != nil {
		LogEvent("Warning: Failed to load backend state: %v", err)
	} else if savedState != nil {
		LogEvent("Successfully loaded persisted backend state. Configured symbol: %s", savedState.Symbol)
		symbol = savedState.Symbol
	}

	// 1. Initialize Memory LOB
	book := lob.NewOrderBook(symbol)

	// Determine if private credentials are simulated
	apiKey := os.Getenv("API_KEY")
	apiSecret := os.Getenv("API_SECRET")
	isSimulated := apiKey == "" || apiKey == "8XGF7VQ5haGqDrcgU4" || dryRun

	if savedState != nil {
		if apiKey != "" && apiKey != "8XGF7VQ5haGqDrcgU4" && !dryRun {
			isSimulated = savedState.IsSimulated
		}
	}

	var connector *exchange.BybitConnector

	// 2. Start WebSocket client (real-time connection to Bybit WebSocket)
	connector = exchange.NewBybitConnector(symbol, book, !isSimulated)
	go connector.Start()

	// 3. Initialize Bybit Private Execution Client
	if isSimulated {
		if dryRun {
			LogEvent("⚠️ RUNNING IN DRY RUN MODE (Historical LOB replayed locally)")
		} else {
			LogEvent("⚠️ RUNNING IN HIGH-FIDELITY SIMULATION MODE (Dummy or missing keys detected)")
		}
	} else {
		LogEvent("🚀 RUNNING IN LIVE TRADING MODE (Bybit Testnet)")
	}

	bybitClient := exchange.NewBybitClient(apiKey, apiSecret, book, isSimulated)

	// 4. Initialize Trailing Take Profit Manager
	trailingMgr := execution.NewTrailingManager(bybitClient, book)
	if savedState != nil && len(savedState.ActiveTrails) > 0 {
		trailingMgr.RestoreTrails(savedState.ActiveTrails)
		LogEvent("Restored %d active trailing states from file", len(savedState.ActiveTrails))
	}
	trailingMgr.Start()

	// 5. Initialize Web Dashboard Server Hub
	webHub := web.NewWebHub()
	webHub.BybitClient = bybitClient
	webHub.Start()

	// Save state helper
	saveState := func(sim bool, stop bool, threshold float64, sym string, capVal float64) {
		state := &execution.SavedState{
			IsSimulated:   sim,
			IsStopped:     stop,
			RiskThreshold: threshold,
			Symbol:        sym,
			Capital:       capVal,
			ActiveTrails:  trailingMgr.GetActiveTrailsMap(),
		}
		if err := execution.SaveBackendState(stateFilePath, state); err != nil {
			log.Printf("Failed to save backend state: %v", err)
		}
	}

	// Wire up state saving to trailing manager updates
	trailingMgr.OnStateChange = func() {
		saveState(bybitClient.IsSimulated(), bybitClient.IsStopped(), webHub.GetRiskThreshold(), book.Symbol, bybitClient.GetCapital())
	}

	// Hook config changes from UI back to BybitClient
	webHub.OnConfigChange = func(sim bool, stop bool, threshold float64, sym string, capVal float64) {
		bybitClient.SetSimulated(sim)
		bybitClient.SetStopped(stop)
		bybitClient.SetCapital(capVal)
		LogEvent("Config updated from Web UI: Simulated=%t, Stopped=%t, RiskThreshold=%.2f, Symbol=%s, Capital=%.2f",
			sim, stop, threshold, sym, capVal)

		// Dynamically update the connector's symbol if we're not in dry run
		if connector != nil {
			connector.SetSymbol(sym)
		}

		saveState(sim, stop, threshold, sym, capVal)

		if stop {
			LogEvent("🚨🚨🚨 EMERGENCY KILL-SWITCH TRIGGERED FROM WEB PANEL!")
			// Cancel all pending orders on exchange
			err := bybitClient.CancelAllOrders(sym)
			if err != nil {
				LogEvent("Failed to cancel active orders during emergency: %v", err)
			}

			// Clear active trailing states and retrieve active positions
			cleared := trailingMgr.ClearTrailsForSymbol(sym)
			for _, trail := range cleared {
				escapeSide := "SELL"
				if trail.Side == "SELL" {
					escapeSide = "BUY"
				}
				LogEvent("🚨 Placing emergency reduceOnly market order to close %s position (Qty: %.4f)", trail.Side, trail.Qty)
				_, err := bybitClient.PlaceEmergencyStopMarket(trail.Symbol, escapeSide, trail.Qty)
				if err != nil {
					LogEvent("Failed to place emergency market order: %v", err)
				}
			}
		}
	}

	// Set initial configuration parameters in the hub
	initStop := false
	initThresh := 2.5
	initCap := 100.0
	if savedState != nil {
		initStop = savedState.IsStopped
		initThresh = savedState.RiskThreshold
		initCap = savedState.Capital
	}
	bybitClient.SetCapital(initCap)
	bybitClient.SetStopped(initStop)
	webHub.UpdateConfig(isSimulated, initStop, initThresh, symbol, initCap)

	// Start Telemetry Broadcast Loop (Pipes live updates to dashboard)
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond) // 10 Hz telemetry rate
		for range ticker.C {
			bids, asks := book.GetSnapshot(200)

			// Format orderbook levels to [price, quantity]
			formattedBids := make([][2]float64, len(bids))
			for i, b := range bids {
				formattedBids[i] = [2]float64{b.Price, b.Quantity}
			}
			formattedAsks := make([][2]float64, len(asks))
			for i, a := range asks {
				formattedAsks[i] = [2]float64{a.Price, a.Quantity}
			}

			// Get active position from trailing manager
			trails := trailingMgr.GetActiveTrails()
			var hasPos bool
			var pSide string
			var pEntry, pQty, tpVal, peakVal float64

			if len(trails) > 0 {
				hasPos = true
				pSide = trails[0].Side
				pEntry = trails[0].EntryPrice
				pQty = trails[0].Qty
				tpVal = trails[0].TPPrice
				peakVal = trails[0].PeakPrice
			}

			logMu.Lock()
			logsCopy := make([]string, len(logBuffer))
			copy(logsCopy, logBuffer)
			logMu.Unlock()

			payload := &web.TelemetryPayload{
				Bids:          formattedBids,
				Asks:          formattedAsks,
				Symbol:        book.Symbol,
				HasPosition:   hasPos,
				PositionSide:  pSide,
				PositionEntry: pEntry,
				PositionQty:   pQty,
				TPPrice:       tpVal,
				PeakPrice:     peakVal,
				Logs:          logsCopy,
				Capital:       bybitClient.GetCapital(),
			}

			webHub.Broadcast(payload)
		}
	}()

	// 6. Spawn HTTP Web Server serving static files from '../frontend/dist'
	go web.StartServer(webHub, "../frontend/dist")

	// 7. Start gRPC Server for Python communication
	port := ":50051"
	lis, err := net.Listen("tcp", port)
	if err != nil {
		LogEvent("Failed to listen on %s: %v", port, err)
		return
	}

	maxMessageSize := 150 * 1024 * 1024 // 150 MB

	grpcServer := grpc.NewServer(
		grpc.MaxSendMsgSize(maxMessageSize),
		grpc.MaxRecvMsgSize(maxMessageSize),
	)

	serverImpl := tradingServer.NewServer(book, bybitClient, trailingMgr)
	pb.RegisterTradingServiceServer(grpcServer, serverImpl)

	LogEvent("Starting Go gRPC server on port %s...", port)
	LogEvent("Max message size configured to %d bytes (150 MB)", maxMessageSize)
	if err := grpcServer.Serve(lis); err != nil {
		LogEvent("Failed to serve gRPC: %v", err)
	}
}

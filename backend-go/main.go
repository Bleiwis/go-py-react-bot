package main

import (
	"bytes"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"

	"path/filepath"
	"regexp"

	"github.com/joho/godotenv"
	"github.com/lewisbernal/trading-bot/backend-go/botmanager"
	"github.com/lewisbernal/trading-bot/backend-go/exchange"
	"github.com/lewisbernal/trading-bot/backend-go/execution"
	tradingServer "github.com/lewisbernal/trading-bot/backend-go/grpc"
	pb "github.com/lewisbernal/trading-bot/backend-go/grpc/trading"
	"github.com/lewisbernal/trading-bot/backend-go/web"
)

var symbolRegex = regexp.MustCompile(`([A-Z]{2,10}USDT)`)

type FilteredSymbolWriter struct{}

func (w *FilteredSymbolWriter) Write(p []byte) (n int, err error) {
	msg := string(p)
	lower := strings.ToLower(msg)

	isInteresting := strings.Contains(msg, "[EXIT]") ||
		strings.Contains(msg, "🚨") ||
		strings.Contains(lower, "emergency") ||
		strings.Contains(lower, "kill") ||
		strings.Contains(lower, "failed") ||
		strings.Contains(lower, "error") ||
		strings.Contains(lower, "exited") ||
		strings.Contains(lower, "balance") ||
		strings.Contains(lower, "started") ||
		strings.Contains(lower, "successfully loaded") ||
		strings.Contains(lower, "running in live")

	if !isInteresting {
		return len(p), nil
	}

	// Write to original standard output (which is redirected to go_backend_DATE.log by run_dev.sh)
	_, _ = os.Stdout.Write(p)

	// Extract symbol if present and log to a symbol-specific file
	matches := symbolRegex.FindStringSubmatch(msg)
	if len(matches) > 1 {
		symbol := matches[1]
		dateStr := time.Now().Format("2006-01-02")
		_ = os.MkdirAll("../log", 0755)
		symbolPath := filepath.Join("../log", "go_backend_"+symbol+"_"+dateStr+".log")
		if f, err := os.OpenFile(symbolPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
			_, _ = f.Write(p)
			_ = f.Close()
		}
	}

	return len(p), nil
}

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
	log.SetOutput(&FilteredSymbolWriter{})

	// Load environment variables from parent folder's .env file
	if err := godotenv.Load("../.env"); err != nil {
		LogEvent("Warning: .env file not found or failed to load: %v", err)
	} else {
		LogEvent("Successfully loaded API credentials from .env file")
	}

	defaultSymbol := "BTCUSDT"

	stateFilePath := "backend-state.json"

	// Determine if private credentials are simulated
	apiKey := os.Getenv("API_KEY")
	apiSecret := os.Getenv("API_SECRET")
	isSimulated := false

	// Initialize Bybit Private Execution Client (shared across all bots)
	bybitClient := exchange.NewBybitClient(apiKey, apiSecret, nil, isSimulated)

	LogEvent("🚀 RUNNING IN LIVE TRADING MODE (Bybit Connection)")
	balances, err := bybitClient.GetSpotBalance()
	if err == nil {
		LogEvent("💰 Initial Balances: %+v", balances)
	} else {
		LogEvent("Warning: Failed to fetch initial balance: %v", err)
	}

	// Initialize BotManager
	botMgr := botmanager.NewBotManager(bybitClient, true)
	defer botMgr.Shutdown()

	var serverImpl *tradingServer.Server

	bybitClient.OnOrderUpdate = func(uo *exchange.OrderUpdate) {
		bot := botMgr.GetBot(uo.Symbol)
		if bot != nil {
			bot.TrailingMgr.ProcessOrderUpdate(uo)
		}
		if serverImpl != nil {
			serverImpl.PushOrderUpdate(uo)
		}
	}

	// Initialize Web Dashboard Server Hub
	webHub := web.NewWebHub()
	webHub.BybitClient = bybitClient
	webHub.Start()

	// Save state helper
	saveState := func() {
		globalConfig := execution.GlobalConfig{
			IsSimulated: webHub.GetIsSimulated(),
			IsStopped:   webHub.GetIsStopped(),
		}

		bots := make(map[string]execution.BotSavedState)
		allTrails := botMgr.GetAllTrailsMaps()

		for _, sym := range botMgr.GetSymbols() {
			config, exists := botMgr.GetBotConfig(sym)
			if !exists {
				continue
			}
			trails := allTrails[sym]
			if trails == nil {
				trails = make(map[string]execution.TrailState)
			}
			bots[sym] = execution.BotSavedState{
				Symbol:          sym,
				Capital:         config.Capital,
				WallSensitivity: config.WallSensitivity,
				StdThreshold:    config.StdThreshold,
				RiskThreshold:   config.RiskThreshold,
				IsActive:        config.IsActive,
				ActiveTrails:    trails,
			}
		}

		state := &execution.SavedState{
			GlobalConfig: globalConfig,
			Bots:         bots,
		}
		if err := execution.SaveBackendState(stateFilePath, state); err != nil {
			log.Printf("Failed to save backend state: %v", err)
		}
	}

	// Coalesce frequent state changes so disk I/O never runs on hot paths.
	stateSaveCh := make(chan struct{}, 1)
	scheduleStateSave := func() {
		select {
		case stateSaveCh <- struct{}{}:
		default:
		}
	}
	go func() {
		ticker := time.NewTicker(300 * time.Millisecond)
		defer ticker.Stop()
		pending := false
		for {
			select {
			case <-stateSaveCh:
				pending = true
			case <-ticker.C:
				if pending {
					saveState()
					pending = false
				}
			}
		}
	}()

	// Wire up state saving to BotManager changes
	botMgr.OnStateChange = func() {
		scheduleStateSave()
	}

	// Load persisted state and restore bots
	savedState, err := execution.LoadBackendState(stateFilePath)
	if err != nil {
		LogEvent("Warning: Failed to load backend state: %v", err)
	}

	if savedState != nil && len(savedState.Bots) > 0 {
		isSimulated = false
		bybitClient.SetSimulated(false)
		bybitClient.SetStopped(savedState.GlobalConfig.IsStopped)

		for sym, botState := range savedState.Bots {
			config := botmanager.BotConfig{
				Capital:         botState.Capital,
				WallSensitivity: botState.WallSensitivity,
				StdThreshold:    botState.StdThreshold,
				RiskThreshold:   botState.RiskThreshold,
				IsActive:        botState.IsActive,
			}
			if err := botMgr.AddBot(sym, config); err != nil {
				LogEvent("Warning: Failed to restore bot %s: %v", sym, err)
				continue
			}
			if len(botState.ActiveTrails) > 0 {
				botMgr.RestoreBotTrails(sym, botState.ActiveTrails)
				LogEvent("Restored %d active trails for %s", len(botState.ActiveTrails), sym)
			}
			LogEvent("Restored bot: %s (active=%t, capital=%.2f)", sym, config.IsActive, config.Capital)
		}

		webHub.UpdateGlobalConfig(false, savedState.GlobalConfig.IsStopped)
	} else {
		// No saved state — create default bot
		bybitClient.SetSimulated(false)
		defaultConfig := botmanager.DefaultBotConfig()
		defaultConfig.IsActive = true // Default bot starts active
		if err := botMgr.AddBot(defaultSymbol, defaultConfig); err != nil {
			LogEvent("Failed to create default bot: %v", err)
		} else {
			LogEvent("Created default bot: %s", defaultSymbol)
		}
		webHub.UpdateGlobalConfig(false, false)
	}

	// Hook global config changes from UI
	webHub.OnGlobalConfigChange = func(sim bool, stop bool) {
		bybitClient.SetSimulated(false)
		bybitClient.SetStopped(stop)
		LogEvent("Global config updated: Stopped=%t", stop)

		if stop {
			LogEvent("🚨🚨🚨 EMERGENCY KILL-SWITCH TRIGGERED FROM WEB PANEL!")
			botMgr.EmergencyStopAll()
		}

		scheduleStateSave()
	}

	// Hook per-bot config changes from UI
	webHub.OnBotConfigChange = func(symbol string, config botmanager.BotConfig) {
		LogEvent("Bot %s config updated: capital=%.2f, wallSens=%.2f, stdThresh=%.2f, active=%t",
			symbol, config.Capital, config.WallSensitivity, config.StdThreshold, config.IsActive)

		if serverImpl != nil {
			serverImpl.PushConfigUpdate(symbol, config.WallSensitivity, config.StdThreshold)
		}

		scheduleStateSave()
	}

	// Start Telemetry Broadcast Loop (Pipes live updates to dashboard)
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond) // 10 Hz telemetry rate
		goPid := os.Getpid()
		var goCpu, goMem, pyCpu, pyMem float64
		var tickCount int
		var cachedBalances map[string]float64

		for range ticker.C {
			tickCount++
			if tickCount%50 == 0 { // Query process stats every 5 seconds
				goCpu, goMem = getProcessResourceUsage(goPid)
				pyCpu, pyMem = getAggregatePythonResourceUsage()
			}

			// Query balance every 5 seconds (50 ticks) or on startup
			if tickCount%50 == 0 || cachedBalances == nil {
				if balances, err := bybitClient.GetSpotBalance(); err == nil {
					cachedBalances = balances
				}
			}

			// Collect all bot telemetry
			botTelemetry := botMgr.GetAllTelemetry()

			logMu.Lock()
			logsCopy := make([]string, len(logBuffer))
			copy(logsCopy, logBuffer)
			logMu.Unlock()

			// Get Connector & gRPC Latencies (use any bot's connector for Bybit latency)
			var bybitLat int64
			for _, sym := range botMgr.GetSymbols() {
				bot := botMgr.GetBot(sym)
				if bot != nil && bot.Connector != nil {
					lat := bot.Connector.GetLastLatencyMs()
					if lat > bybitLat {
						bybitLat = lat
					}
				}
			}

			var grpcLat int64
			if serverImpl != nil {
				grpcLat = serverImpl.GetLastGrpcLatencyMs()
			}

			payload := &web.MultiTelemetryPayload{
				Bots:           botTelemetry,
				Balances:       cachedBalances,
				Logs:           logsCopy,
				BybitLatencyMs: bybitLat,
				GrpcLatencyMs:  grpcLat,
				GoCpu:          goCpu,
				GoMem:          goMem,
				PyCpu:          pyCpu,
				PyMem:          pyMem,
			}

			webHub.BroadcastMulti(payload)
		}
	}()

	// Spawn HTTP Web Server
	go web.StartServer(webHub, botMgr, "../frontend/dist")

	// Start gRPC Server for Python communication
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

	serverImpl = tradingServer.NewServer(botMgr, bybitClient)
	pb.RegisterTradingServiceServer(grpcServer, serverImpl)

	LogEvent("Starting Go gRPC server on port %s...", port)
	LogEvent("Max message size configured to %d bytes (150 MB)", maxMessageSize)
	if err := grpcServer.Serve(lis); err != nil {
		LogEvent("Failed to serve gRPC: %v", err)
	}
}

func getProcessResourceUsage(pid int) (float64, float64) {
	if pid <= 0 {
		return 0, 0
	}
	cmd := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "%cpu,rss")
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if err != nil {
		return 0, 0
	}
	lines := strings.Split(out.String(), "\n")
	if len(lines) < 2 {
		return 0, 0
	}
	fields := strings.Fields(lines[1])
	if len(fields) < 2 {
		return 0, 0
	}
	cpu, _ := strconv.ParseFloat(fields[0], 64)
	rssKb, _ := strconv.ParseFloat(fields[1], 64)
	rssMb := rssKb / 1024.0
	return cpu, rssMb
}

// getAggregatePythonResourceUsage sums CPU and memory from all Python client processes.
func getAggregatePythonResourceUsage() (float64, float64) {
	cmd := exec.Command("pgrep", "-f", "strategy-python/grpc/client.py")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return 0, 0
	}

	var totalCpu, totalMem float64
	pidStr := strings.TrimSpace(out.String())
	for _, line := range strings.Split(pidStr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		pid, err := strconv.Atoi(line)
		if err != nil {
			continue
		}
		cpu, mem := getProcessResourceUsage(pid)
		totalCpu += cpu
		totalMem += mem
	}
	return totalCpu, totalMem
}

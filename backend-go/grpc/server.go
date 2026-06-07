package grpc

import (
	"context"
	"io"
	"log"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/lewisbernal/trading-bot/backend-go/botmanager"
	"github.com/lewisbernal/trading-bot/backend-go/exchange"
	pb "github.com/lewisbernal/trading-bot/backend-go/grpc/trading"
)

// Server implements the TradingService protobuf service.
type Server struct {
	pb.UnimplementedTradingServiceServer
	botMgr            *botmanager.BotManager
	client            *exchange.BybitClient
	subscribers       map[chan *configUpdate]bool
	subscribersMu     sync.Mutex
	lastGrpcLatencyMs int64
	latencyMu         sync.RWMutex
}

// configUpdate wraps a config event with the target symbol.
type configUpdate struct {
	Symbol string
	Event  *pb.ConfigEvent
}

// NewServer creates a new instance of the gRPC Server.
func NewServer(botMgr *botmanager.BotManager, client *exchange.BybitClient) *Server {
	return &Server{
		botMgr:      botMgr,
		client:      client,
		subscribers: make(map[chan *configUpdate]bool),
	}
}

// PushConfigUpdate pushes a new dynamic configuration event to all active streaming subscribers for a specific symbol.
func (s *Server) PushConfigUpdate(symbol string, wallSensitivity, stdThreshold float64) {
	event := &pb.ConfigEvent{
		WallSensitivity: wallSensitivity,
		StdThreshold:    stdThreshold,
		TimestampNs:     uint64(time.Now().UnixNano()),
	}
	update := &configUpdate{
		Symbol: symbol,
		Event:  event,
	}
	s.subscribersMu.Lock()
	defer s.subscribersMu.Unlock()
	for ch := range s.subscribers {
		select {
		case ch <- update:
		default: // non-blocking push
		}
	}
}

// GetLastGrpcLatencyMs returns the latest measured Go-Python gRPC latency in milliseconds.
func (s *Server) GetLastGrpcLatencyMs() int64 {
	s.latencyMu.RLock()
	defer s.latencyMu.RUnlock()
	return s.lastGrpcLatencyMs
}

func mapDeltaToMarketEvent(delta *pb.OrderBookDelta) *pb.MarketEvent {
	return &pb.MarketEvent{
		Event: &pb.MarketEvent_Delta{Delta: delta},
	}
}

// StreamMarketData streams high-throughput real-time Limit Order Book snapshots to the Python client.
func (s *Server) StreamMarketData(stream pb.TradingService_StreamMarketDataServer) error {
	// Default symbol — will be updated by client's first request
	var subscribeSymbol string
	var subscribeMu sync.RWMutex

	recvErrCh := make(chan error, 1)

	// Register subscriber for dynamic config updates
	configCh := make(chan *configUpdate, 10)
	s.subscribersMu.Lock()
	s.subscribers[configCh] = true
	s.subscribersMu.Unlock()
	defer func() {
		s.subscribersMu.Lock()
		delete(s.subscribers, configCh)
		s.subscribersMu.Unlock()
	}()

	// Drain client-side stream messages without blocking market event emission.
	go func() {
		for {
			req, err := stream.Recv()
			if err != nil {
				if err == io.EOF {
					recvErrCh <- nil
					return
				}
				recvErrCh <- err
				return
			}

			if req.TimestampNs != 0 {
				lat := time.Since(time.Unix(0, int64(req.TimestampNs))).Milliseconds()
				s.latencyMu.Lock()
				s.lastGrpcLatencyMs = lat
				s.latencyMu.Unlock()
			}

			if req.Symbol != "" {
				subscribeMu.Lock()
				subscribeSymbol = req.Symbol
				subscribeMu.Unlock()
				log.Printf("Client updated live LOB subscription to symbol: %s", req.Symbol)
			}
		}
	}()

	log.Printf("Client connected to live LOB bidi stream")

	ticker := time.NewTicker(5 * time.Millisecond) // Poll/dispatch every 5ms (200 Hz snapshot frequency)
	defer ticker.Stop()

	var seq uint64 = 0
	for {
		select {
		case <-stream.Context().Done():
			log.Printf("Client unsubscribed from LOB stream: %v", stream.Context().Err())
			return stream.Context().Err()
		case recvErr := <-recvErrCh:
			if recvErr != nil {
				log.Printf("Client request stream closed with error: %v", recvErr)
				return recvErr
			}
			log.Printf("Client closed request side of live LOB stream")
			recvErrCh = nil
		case cfg := <-configCh:
			// Only forward config updates for the symbol this client is subscribed to
			subscribeMu.RLock()
			targetSym := subscribeSymbol
			subscribeMu.RUnlock()
			if cfg.Symbol != targetSym {
				continue
			}
			event := &pb.MarketEvent{
				Event: &pb.MarketEvent_Config{Config: cfg.Event},
			}
			if err := stream.Send(event); err != nil {
				log.Printf("Error sending config to Python: %v", err)
				return err
			}
		case <-ticker.C:
			subscribeMu.RLock()
			targetSymbol := subscribeSymbol
			subscribeMu.RUnlock()

			if targetSymbol == "" {
				continue
			}

			// Look up the correct bot's order book
			bot := s.botMgr.GetBot(targetSymbol)
			if bot == nil {
				continue
			}

			seq++
			depthVal := 50
			if envDepth := os.Getenv("ORDERBOOK_DEPTH"); envDepth != "" {
				if parsed, err := strconv.Atoi(envDepth); err == nil && parsed > 0 {
					depthVal = parsed
				}
			}
			shmBids, shmAsks := bot.Book.GetShmSnapshot(depthVal)

			// Wait until WebSocket ingests data from exchange
			if len(shmBids) == 0 || len(shmAsks) == 0 {
				continue
			}

			tsNs := uint64(time.Now().UnixNano())
			if bot.Shm != nil {
				bot.Shm.Write(seq, tsNs, shmBids, shmAsks)
			}

			delta := &pb.OrderBookDelta{
				Symbol:         targetSymbol,
				TimestampNs:    tsNs,
				Bids:           nil,
				Asks:           nil,
				SequenceNumber: seq,
			}

			event := mapDeltaToMarketEvent(delta)

			if err := stream.Send(event); err != nil {
				log.Printf("Error sending LOB snapshot to Python: %v", err)
				return err
			}

			if seq%500 == 0 {
				log.Printf("Dispatched %d live LOB updates for %s. Best Bid=%.2f, Best Ask=%.2f",
					seq, targetSymbol, shmBids[0].Price, shmAsks[0].Price)
			}
		}
	}
}

// SendTradeSignal receives trading signals from Python, enforces filters, places order, and spins trailing TP.
func (s *Server) SendTradeSignal(ctx context.Context, signal *pb.TradeSignal) (*pb.OrderState, error) {
	if signal.Action == pb.TradeSignal_KILL_SWITCH {
		log.Printf("🚨🚨🚨 EMERGENCY KILL-SWITCH RECEIVED FOR %s!", signal.Symbol)

		// Use BotManager's emergency stop for this symbol
		err := s.botMgr.EmergencyStopBot(signal.Symbol)
		if err != nil {
			log.Printf("BotManager emergency stop failed: %v", err)
		}

		return &pb.OrderState{
			SignalId:    signal.SignalId,
			Symbol:      signal.Symbol,
			Status:      pb.OrderState_CANCELLED,
			Message:     "Emergency Kill-Switch triggered. All orders cancelled and positions closed.",
			TimestampNs: uint64(time.Now().UnixNano()),
		}, nil
	}

	action := "BUY"
	if signal.Action == pb.TradeSignal_SELL {
		action = "SELL"
	}

	orderType := "Limit"
	if signal.Type == pb.TradeSignal_MARKET {
		orderType = "Market"
	}

	log.Printf("Received TradeSignal to execute: Symbol=%s, Action=%s, TargetPrice=%.2f, Qty=%.4f, Type=%s",
		signal.Symbol, action, signal.Price, signal.Quantity, orderType)

	// Place order through private client. Includes Maker check.
	orderId, filledPrice, finalQty, err := s.client.PlaceOrder(action, signal.Symbol, signal.Price, signal.Quantity, orderType)
	if err != nil {
		log.Printf("Trade Execution Failed: %v", err)
		return &pb.OrderState{
			SignalId:    signal.SignalId,
			Symbol:      signal.Symbol,
			Status:      pb.OrderState_REJECTED,
			Message:     err.Error(),
			TimestampNs: uint64(time.Now().UnixNano()),
		}, nil
	}

	// Route the trailing TP to the correct bot's trailing manager
	bot := s.botMgr.GetBot(signal.Symbol)
	if bot != nil {
		trailingOffsetPct := 0.5
		if raw := os.Getenv("TRAILING_OFFSET_PCT"); raw != "" {
			if parsed, parseErr := strconv.ParseFloat(raw, 64); parseErr == nil && parsed > 0 {
				trailingOffsetPct = parsed
			}
		}
		trailingOffsetAbs := filledPrice * trailingOffsetPct / 100.0
		bot.TrailingMgr.AddTrail(orderId, action, filledPrice, finalQty, trailingOffsetAbs)
	}

	state := &pb.OrderState{
		SignalId:           signal.SignalId,
		OrderId:            orderId,
		Symbol:             signal.Symbol,
		Status:             pb.OrderState_FILLED,
		AverageFilledPrice: filledPrice,
		FilledQuantity:     finalQty,
		RemainingQuantity:  0.0,
		Message:            "Order successfully filled. Trailing Take Profit active.",
		TimestampNs:        uint64(time.Now().UnixNano()),
	}

	return state, nil
}

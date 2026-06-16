package grpc

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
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
	orderSubscribers  map[chan *exchange.OrderUpdate]bool
	orderSubsMu       sync.Mutex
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
		botMgr:           botMgr,
		client:           client,
		subscribers:      make(map[chan *configUpdate]bool),
		orderSubscribers: make(map[chan *exchange.OrderUpdate]bool),
	}
}

// PushOrderUpdate forwards private order updates to stream subscribers.
func (s *Server) PushOrderUpdate(uo *exchange.OrderUpdate) {
	if uo == nil {
		return
	}
	s.orderSubsMu.Lock()
	defer s.orderSubsMu.Unlock()
	for ch := range s.orderSubscribers {
		select {
		case ch <- uo:
		default:
		}
	}
}

func isFilledStatus(status string) bool {
	return status == "Filled" || status == "FILLED"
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

	orderCh := make(chan *exchange.OrderUpdate, 64)
	s.orderSubsMu.Lock()
	s.orderSubscribers[orderCh] = true
	s.orderSubsMu.Unlock()

	defer func() {
		s.subscribersMu.Lock()
		delete(s.subscribers, configCh)
		s.subscribersMu.Unlock()

		s.orderSubsMu.Lock()
		delete(s.orderSubscribers, orderCh)
		s.orderSubsMu.Unlock()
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

	depthVal := 50
	if envDepth := os.Getenv("ORDERBOOK_DEPTH"); envDepth != "" {
		if parsed, err := strconv.Atoi(envDepth); err == nil && parsed > 0 {
			depthVal = parsed
		}
	}

	// Light poller that only dispatches when the book sequence/update timestamp changes.
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()

	var syntheticSeq uint64
	var lastStreamSymbol string
	var lastDispatchedSeq uint64
	var lastDispatchedUpdateNs int64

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
		case uo := <-orderCh:
			subscribeMu.RLock()
			targetSym := subscribeSymbol
			subscribeMu.RUnlock()

			if targetSym == "" || uo == nil || uo.Symbol != targetSym || !isFilledStatus(uo.Status) {
				continue
			}

			fillTsNs := uint64(time.Now().UnixNano())
			if uo.CreatedTime > 0 {
				fillTsNs = uint64(uo.CreatedTime) * uint64(time.Millisecond)
			}

			event := &pb.MarketEvent{
				Event: &pb.MarketEvent_Fill{Fill: &pb.FillEvent{
					OrderId:     uo.OrderId,
					Symbol:      uo.Symbol,
					Side:        uo.Side,
					Price:       uo.Price,
					Quantity:    uo.Qty,
					Fee:         0,
					TimestampNs: fillTsNs,
				}},
			}

			if err := stream.Send(event); err != nil {
				log.Printf("Error sending fill event to Python: %v", err)
				return err
			}
		case <-ticker.C:
			subscribeMu.RLock()
			targetSymbol := subscribeSymbol
			subscribeMu.RUnlock()

			if targetSymbol == "" {
				continue
			}

			if targetSymbol != lastStreamSymbol {
				lastStreamSymbol = targetSymbol
				lastDispatchedSeq = 0
				lastDispatchedUpdateNs = 0
			}

			// Look up the correct bot's order book
			bot := s.botMgr.GetBot(targetSymbol)
			if bot == nil {
				continue
			}

			bookSeq := bot.Book.GetSequence()
			bookUpdateNs := bot.Book.LastUpdateNs()
			if bookSeq == lastDispatchedSeq && bookUpdateNs == lastDispatchedUpdateNs {
				continue
			}

			shmBids, shmAsks := bot.Book.GetShmSnapshot(depthVal)

			// Wait until WebSocket ingests data from exchange
			if len(shmBids) == 0 || len(shmAsks) == 0 {
				continue
			}

			seqOut := bookSeq
			if seqOut == 0 {
				syntheticSeq++
				seqOut = syntheticSeq
			}

			tsNs := uint64(time.Now().UnixNano())
			if bookUpdateNs > 0 {
				tsNs = uint64(bookUpdateNs)
			}

			lastDispatchedSeq = bookSeq
			lastDispatchedUpdateNs = bookUpdateNs

			if bot.Shm != nil {
				bot.Shm.Write(seqOut, tsNs, shmBids, shmAsks)
			}

			delta := &pb.OrderBookDelta{
				Symbol:         targetSymbol,
				TimestampNs:    tsNs,
				Bids:           nil,
				Asks:           nil,
				SequenceNumber: seqOut,
			}

			event := mapDeltaToMarketEvent(delta)

			if err := stream.Send(event); err != nil {
				log.Printf("Error sending LOB snapshot to Python: %v", err)
				return err
			}

			if seqOut%500 == 0 {
				log.Printf("Dispatched %d live LOB updates for %s. Best Bid=%.2f, Best Ask=%.2f",
					seqOut, targetSymbol, shmBids[0].Price, shmAsks[0].Price)
			}
		}
	}
}

// SendTradeSignal receives trading signals from Python, enforces filters, places order, and spins trailing TP.
func (s *Server) SendTradeSignal(ctx context.Context, signal *pb.TradeSignal) (*pb.OrderState, error) {
	if signal.Action == pb.TradeSignal_KILL_SWITCH {
		log.Printf("🚨🚨🚨 EMERGENCY KILL-SWITCH RECEIVED FOR %s!", signal.Symbol)

		// Use BotManager's emergency stop for this symbol
		err := s.botMgr.EmergencyStopBot(signal.Symbol, "KILL_SWITCH")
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

	if signal.Action == pb.TradeSignal_CANCEL {
		log.Printf("❌ CANCEL SIGNAL RECEIVED FOR %s, OrderId/SignalId=%s", signal.Symbol, signal.SignalId)
		err := s.client.CancelOrder(signal.Symbol, signal.SignalId)
		if err != nil {
			log.Printf("Failed to cancel order: %v", err)
			return &pb.OrderState{
				SignalId:    signal.SignalId,
				Symbol:      signal.Symbol,
				Status:      pb.OrderState_REJECTED,
				Message:     "Failed to cancel order: " + err.Error(),
				TimestampNs: uint64(time.Now().UnixNano()),
			}, nil
		}

		bot := s.botMgr.GetBot(signal.Symbol)
		if bot != nil {
			bot.TrailingMgr.RemoveTrailByParentID(signal.SignalId)
		}

		return &pb.OrderState{
			SignalId:    signal.SignalId,
			Symbol:      signal.Symbol,
			Status:      pb.OrderState_CANCELLED,
			Message:     "Order successfully cancelled.",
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

	bot := s.botMgr.GetBot(signal.Symbol)
	if bot == nil {
		return &pb.OrderState{
			SignalId:    signal.SignalId,
			Symbol:      signal.Symbol,
			Status:      pb.OrderState_REJECTED,
			Message:     "Bot not found for symbol",
			TimestampNs: uint64(time.Now().UnixNano()),
		}, nil
	}

	// Spot strategy guard: do not open direct SELL entries from Python.
	if signal.Action == pb.TradeSignal_SELL {
		return &pb.OrderState{
			SignalId:    signal.SignalId,
			Symbol:      signal.Symbol,
			Status:      pb.OrderState_REJECTED,
			Message:     "Spot mode: direct SELL entries are disabled. Exit is managed after BUY fill.",
			TimestampNs: uint64(time.Now().UnixNano()),
		}, nil
	}

	pendingParentIDs, hasFilled := bot.TrailingMgr.SnapshotEntryState()
	if hasFilled {
		return &pb.OrderState{
			SignalId:    signal.SignalId,
			Symbol:      signal.Symbol,
			Status:      pb.OrderState_REJECTED,
			Message:     "Active filled position exists. New BUY entry is blocked.",
			TimestampNs: uint64(time.Now().UnixNano()),
		}, nil
	}

	if len(pendingParentIDs) > 0 {
		for _, parentID := range pendingParentIDs {
			if err := s.client.CancelOrder(signal.Symbol, parentID); err != nil {
				msg := fmt.Sprintf("Failed to cancel pending BUY %s before replace: %v", parentID, err)
				log.Printf("Trade Execution Blocked: %s", msg)
				return &pb.OrderState{
					SignalId:    signal.SignalId,
					Symbol:      signal.Symbol,
					Status:      pb.OrderState_REJECTED,
					Message:     msg,
					TimestampNs: uint64(time.Now().UnixNano()),
				}, nil
			}
			bot.TrailingMgr.RemoveTrailByParentID(parentID)
		}
		log.Printf("Replaced pending BUY entries for %s before placing new order", signal.Symbol)
	}

	// Extra restart guard: cancel stale open BUY orders that may exist on exchange but not in memory.
	if openOrders, err := s.client.GetOpenOrders(signal.Symbol); err == nil {
		for _, ord := range openOrders {
			if !strings.EqualFold(ord.Side, "BUY") {
				continue
			}
			if err := s.client.CancelOrder(signal.Symbol, ord.OrderId); err != nil {
				msg := fmt.Sprintf("Failed to cancel stale open BUY %s before new entry: %v", ord.OrderId, err)
				log.Printf("Trade Execution Blocked: %s", msg)
				return &pb.OrderState{
					SignalId:    signal.SignalId,
					Symbol:      signal.Symbol,
					Status:      pb.OrderState_REJECTED,
					Message:     msg,
					TimestampNs: uint64(time.Now().UnixNano()),
				}, nil
			}
			log.Printf("Cancelled stale open BUY %s on %s before new entry", ord.OrderId, signal.Symbol)
		}
	}

	log.Printf("Received TradeSignal to execute: Symbol=%s, Action=%s, TargetPrice=%.2f, Qty=%.4f, Type=%s",
		signal.Symbol, action, signal.Price, signal.Quantity, orderType)

	// Place order through private client. Includes Maker check.
	orderId, filledPrice, finalQty, err := s.client.PlaceOrder(action, signal.Symbol, signal.Price, signal.Quantity, orderType)
	if err != nil {
		log.Printf("Trade Execution Failed: symbol=%s action=%s type=%s qty=%.8f price=%.8f err=%v", signal.Symbol, action, orderType, signal.Quantity, signal.Price, err)
		return &pb.OrderState{
			SignalId:    signal.SignalId,
			Symbol:      signal.Symbol,
			Status:      pb.OrderState_REJECTED,
			Message:     err.Error(),
			TimestampNs: uint64(time.Now().UnixNano()),
		}, nil
	}

	// Route the trailing TP to the correct bot's trailing manager.
	trailingOffsetPct := 0.5
	if raw := os.Getenv("TRAILING_OFFSET_PCT"); raw != "" {
		if parsed, parseErr := strconv.ParseFloat(raw, 64); parseErr == nil && parsed > 0 {
			trailingOffsetPct = parsed
		}
	}
	trailingOffsetAbs := filledPrice * trailingOffsetPct / 100.0
	bot.TrailingMgr.AddTrail(orderId, action, filledPrice, finalQty, trailingOffsetAbs)

	stateStatus := pb.OrderState_PENDING
	stateMsg := "Order accepted. Awaiting exchange fill."
	if s.client.IsSimulated() {
		stateStatus = pb.OrderState_FILLED
		stateMsg = "Order successfully filled. Trailing Take Profit active."
	}

	state := &pb.OrderState{
		SignalId:           signal.SignalId,
		OrderId:            orderId,
		Symbol:             signal.Symbol,
		Status:             stateStatus,
		AverageFilledPrice: filledPrice,
		FilledQuantity:     finalQty,
		RemainingQuantity:  0.0,
		Message:            stateMsg,
		TimestampNs:        uint64(time.Now().UnixNano()),
	}

	return state, nil
}

package grpc

import (
	"context"
	"io"
	"log"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/lewisbernal/trading-bot/backend-go/exchange"
	"github.com/lewisbernal/trading-bot/backend-go/execution"
	pb "github.com/lewisbernal/trading-bot/backend-go/grpc/trading"
	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

// Server implements the TradingService protobuf service.
type Server struct {
	pb.UnimplementedTradingServiceServer
	book        *lob.OrderBook
	client      *exchange.BybitClient
	trailingMgr *execution.TrailingManager
}

// NewServer creates a new instance of the gRPC Server, referencing the memory order book and execution layers.
func NewServer(book *lob.OrderBook, client *exchange.BybitClient, trailingMgr *execution.TrailingManager) *Server {
	return &Server{
		book:        book,
		client:      client,
		trailingMgr: trailingMgr,
	}
}

func mapDeltaToMarketEvent(delta *pb.OrderBookDelta) *pb.MarketEvent {
	return &pb.MarketEvent{
		Event: &pb.MarketEvent_Delta{Delta: delta},
	}
}

// StreamMarketData streams high-throughput real-time Limit Order Book snapshots to the Python client.
func (s *Server) StreamMarketData(stream pb.TradingService_StreamMarketDataServer) error {
	subscribeSymbol := s.book.Symbol
	var subscribeMu sync.RWMutex

	recvErrCh := make(chan error, 1)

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
		case <-ticker.C:
			seq++

			bids, asks := s.book.GetSnapshot(50) // Top 50 levels for strategy analysis

			// Wait until WebSocket ingests data from exchange
			if len(bids) == 0 || len(asks) == 0 {
				continue
			}

			delta := &pb.OrderBookDelta{
				Symbol:         s.book.Symbol,
				TimestampNs:    uint64(time.Now().UnixNano()),
				Bids:           bids,
				Asks:           asks,
				SequenceNumber: seq,
			}

			subscribeMu.RLock()
			targetSymbol := subscribeSymbol
			subscribeMu.RUnlock()
			if targetSymbol != "" {
				delta.Symbol = targetSymbol
			}

			event := mapDeltaToMarketEvent(delta)

			if err := stream.Send(event); err != nil {
				log.Printf("Error sending LOB snapshot to Python: %v", err)
				return err
			}

			if seq%500 == 0 {
				log.Printf("Dispatched %d live LOB updates. Best Bid=%.2f, Best Ask=%.2f",
					seq, bids[0].Price, asks[0].Price)
			}
		}
	}
}

// SendTradeSignal receives trading signals from Python, enforces filters, places order, and spins trailing TP.
func (s *Server) SendTradeSignal(ctx context.Context, signal *pb.TradeSignal) (*pb.OrderState, error) {
	if signal.Action == pb.TradeSignal_KILL_SWITCH {
		log.Printf("🚨🚨🚨 EMERGENCY KILL-SWITCH RECEIVED FOR %s!", signal.Symbol)

		// 1. Clear active trailing states and retrieve active positions
		cleared := s.trailingMgr.ClearTrailsForSymbol(signal.Symbol)

		// 2. Cancel all pending orders on exchange
		err := s.client.CancelAllOrders(signal.Symbol)
		if err != nil {
			log.Printf("Failed to cancel active orders during emergency: %v", err)
		}

		// 3. Close active positions using STOP_MARKET reduceOnly orders
		for _, trail := range cleared {
			escapeSide := "SELL"
			if trail.Side == "SELL" {
				escapeSide = "BUY"
			}

			log.Printf("🚨 Placing reduceOnly STOP_MARKET order to escape %s position (Qty: %.4f)", trail.Side, trail.Qty)
			_, err := s.client.PlaceEmergencyStopMarket(trail.Symbol, escapeSide, trail.Qty)
			if err != nil {
				log.Printf("Failed to place emergency market order: %v", err)
			}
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

	log.Printf("Received TradeSignal to execute: Symbol=%s, Action=%s, TargetPrice=%.2f, Qty=%.4f",
		signal.Symbol, action, signal.Price, signal.Quantity)

	// Place order through private client. Includes Maker check.
	orderId, filledPrice, finalQty, err := s.client.PlaceOrder(action, signal.Symbol, signal.Price, signal.Quantity)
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

	// Start Trailing TP using percentage offset to be symbol-agnostic.
	trailingOffsetPct := 0.5
	if raw := os.Getenv("TRAILING_OFFSET_PCT"); raw != "" {
		if parsed, parseErr := strconv.ParseFloat(raw, 64); parseErr == nil && parsed > 0 {
			trailingOffsetPct = parsed
		}
	}
	trailingOffsetAbs := filledPrice * trailingOffsetPct / 100.0
	s.trailingMgr.AddTrail(orderId, action, filledPrice, finalQty, trailingOffsetAbs)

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

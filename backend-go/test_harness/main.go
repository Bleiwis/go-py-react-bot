package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"google.golang.org/grpc"

	pb "github.com/lewisbernal/trading-bot/backend-go/grpc/trading"
	"github.com/lewisbernal/trading-bot/backend-go/botmanager"
	"github.com/lewisbernal/trading-bot/backend-go/lob"
	"github.com/lewisbernal/trading-bot/backend-go/web"
)

type TestBybitData struct {
	Type string `json:"type"`
	Ts   int64  `json:"ts"`
	Data struct {
		Symbol string     `json:"s"`
		Bids   [][]string `json:"b"`
		Asks   [][]string `json:"a"`
	} `json:"data"`
}

type SimulatedOrder struct {
	OrderID     string
	Symbol      string
	Side        string // "BUY" or "SELL"
	Price       float64
	Qty         float64
	VolumeAhead float64
	Filled      bool
}

var (
	ordersMu     sync.Mutex
	activeOrders = make(map[string]*SimulatedOrder)
	logMu        sync.Mutex
	logBuffer    []string
)

func appendLogf(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	log.Printf("%s", msg)

	logMu.Lock()
	logBuffer = append(logBuffer, time.Now().Format("15:04:05")+" "+msg)
	if len(logBuffer) > 200 {
		logBuffer = logBuffer[len(logBuffer)-200:]
	}
	logMu.Unlock()
}

type TestServer struct {
	pb.UnimplementedTradingServiceServer
	filePath      string
	book          *lob.OrderBook
	bookMu        sync.Mutex
	makerFeeRate  float64
	takerFeeRate  float64
	hub           *web.WebHub
	telemetryMu   sync.Mutex
	hasPosition   bool
	positionSide  string
	positionEntry float64
	positionQty   float64
	lastFill      *web.FillEventPayload
}

func (s *TestServer) applyFillToTelemetry(order *SimulatedOrder, timestampNs uint64) {
	s.telemetryMu.Lock()
	defer s.telemetryMu.Unlock()

	s.lastFill = &web.FillEventPayload{
		OrderID:     order.OrderID,
		Symbol:      order.Symbol,
		Side:        order.Side,
		Price:       order.Price,
		Quantity:    order.Qty,
		TimestampNs: timestampNs,
	}

	if order.Side == "BUY" {
		s.hasPosition = true
		s.positionSide = "BUY"
		s.positionEntry = order.Price
		s.positionQty = order.Qty
		return
	}

	if order.Side == "SELL" {
		s.hasPosition = false
		s.positionSide = ""
		s.positionEntry = 0
		s.positionQty = 0
	}
}

func (s *TestServer) telemetrySnapshot() (bool, string, float64, float64, *web.FillEventPayload) {
	s.telemetryMu.Lock()
	defer s.telemetryMu.Unlock()

	fill := s.lastFill
	s.lastFill = nil

	return s.hasPosition, s.positionSide, s.positionEntry, s.positionQty, fill
}

func getEnvFloat64(name string, fallback float64) float64 {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}

	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		log.Printf("Invalid %s=%q, using fallback %.6f", name, value, fallback)
		return fallback
	}

	return parsed
}

func getQuantityAtPrice(book *lob.OrderBook, price float64, side string) float64 {
	if book == nil {
		return 0
	}
	bids, asks := book.GetSnapshot(100)
	if side == "BUY" {
		for _, b := range bids {
			if b.Price == price {
				return b.Quantity
			}
		}
	} else {
		for _, a := range asks {
			if a.Price == price {
				return a.Quantity
			}
		}
	}
	return 0
}

func (s *TestServer) StreamMarketData(stream pb.TradingService_StreamMarketDataServer) error {
	// 1. Wait for initial request to identify symbol
	req, err := stream.Recv()
	if err != nil {
		log.Printf("Failed to receive initial streaming request: %v", err)
		return err
	}
	symbol := req.Symbol
	appendLogf("Starting lock-step historical replay stream for symbol: %s...", symbol)

	file, err := os.Open(s.filePath)
	if err != nil {
		log.Printf("Error opening historical file: %v", err)
		return err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	book := lob.NewOrderBook(symbol)

	s.bookMu.Lock()
	s.book = book
	s.bookMu.Unlock()

	var seq uint64 = 0
	startTime := time.Now()
	var lastVirtualTime int64 = 0

	for scanner.Scan() {
		line := scanner.Bytes()
		var msg TestBybitData
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}

		// Snapshot quantities before delta update to track volume decreases
		oldQuantities := make(map[string]float64)
		ordersMu.Lock()
		for _, order := range activeOrders {
			if !order.Filled {
				oldQuantities[order.OrderID] = getQuantityAtPrice(book, order.Price, order.Side)
			}
		}
		ordersMu.Unlock()

		isSnapshot := msg.Type == "snapshot"
		book.Update(msg.Data.Bids, msg.Data.Asks, isSnapshot)

		// Get current LOB snapshot to send
		bids, asks := book.GetSnapshot(200)
		if len(bids) == 0 || len(asks) == 0 {
			continue
		}

		seq++
		lastVirtualTime = msg.Ts

		// Check for fills after delta update
		ordersMu.Lock()
		for _, order := range activeOrders {
			if order.Filled {
				continue
			}
			crossedFill := false

			// 1. Check if the order has been crossed by best bid/ask
			bestBid := bids[0].Price
			bestAsk := asks[0].Price

			if order.Side == "BUY" && bestAsk <= order.Price {
				order.Filled = true
				crossedFill = true
			} else if order.Side == "SELL" && bestBid >= order.Price {
				order.Filled = true
				crossedFill = true
			}

			// 2. Check if passive matching occurred (VolumeAhead consumed)
			if !order.Filled {
				qtyNew := getQuantityAtPrice(book, order.Price, order.Side)
				qtyOld := oldQuantities[order.OrderID]
				if qtyNew < qtyOld {
					decrease := qtyOld - qtyNew
					order.VolumeAhead -= decrease
					if order.VolumeAhead <= 0 {
						order.Filled = true
					}
				}
			}

			if order.Filled {
				feeRate := s.makerFeeRate
				if crossedFill {
					feeRate = s.takerFeeRate
				}
				feePaid := order.Price * order.Qty * feeRate
				s.applyFillToTelemetry(order, uint64(msg.Ts*1_000_000))
				log.Printf("🔔 [Broker] Simulated order %s FILLED at %.4f Qty %.4f", order.OrderID, order.Price, order.Qty)
				fillEvent := &pb.MarketEvent{
					Event: &pb.MarketEvent_Fill{
						Fill: &pb.FillEvent{
							OrderId:     order.OrderID,
							Symbol:      order.Symbol,
							Side:        order.Side,
							Price:       order.Price,
							Quantity:    order.Qty,
							Fee:         feePaid,
							TimestampNs: uint64(msg.Ts * 1_000_000),
						},
					},
				}
				// Send FillEvent down the stream
				if err := stream.Send(fillEvent); err != nil {
					ordersMu.Unlock()
					return err
				}
				// Wait for confirmation on the stream
				if _, err := stream.Recv(); err != nil {
					ordersMu.Unlock()
					return err
				}
				delete(activeOrders, order.OrderID)
			}
		}
		ordersMu.Unlock()

		// Set TimestampNs to historical event time in nanoseconds
		delta := &pb.OrderBookDelta{
			Symbol:         symbol,
			TimestampNs:    uint64(msg.Ts * 1_000_000), // Virtual Clock
			Bids:           bids,
			Asks:           asks,
			SequenceNumber: seq,
		}

		marketEvent := &pb.MarketEvent{
			Event: &pb.MarketEvent_Delta{
				Delta: delta,
			},
		}

		if s.hub != nil {
			hasPos, posSide, posEntry, posQty, lastFill := s.telemetrySnapshot()

			formattedBids := make([][2]float64, len(bids))
			for i, b := range bids {
				formattedBids[i] = [2]float64{b.Price, b.Quantity}
			}

			formattedAsks := make([][2]float64, len(asks))
			for i, a := range asks {
				formattedAsks[i] = [2]float64{a.Price, a.Quantity}
			}

			logMu.Lock()
			logsCopy := make([]string, len(logBuffer))
			copy(logsCopy, logBuffer)
			logMu.Unlock()

			botTelemetry := map[string]*botmanager.BotTelemetry{
				symbol: {
					Bids:          formattedBids,
					Asks:          formattedAsks,
					Symbol:        symbol,
					IsActive:      true,
					HasPosition:   hasPos,
					PositionSide:  posSide,
					PositionEntry: posEntry,
					PositionQty:   posQty,
				},
			}
			s.hub.BroadcastMulti(&web.MultiTelemetryPayload{
				Bots:     botTelemetry,
				Logs:     logsCopy,
				LastFill: lastFill,
			})
		}

		// Send to gRPC stream
		if err := stream.Send(marketEvent); err != nil {
			log.Printf("gRPC Stream failed at sequence %d: %v", seq, err)
			return err
		}

		// Backpressure Flow Control: Wait for Python client confirmation
		if _, err := stream.Recv(); err != nil {
			log.Printf("gRPC Stream confirmation failed/client disconnected at sequence %d: %v", seq, err)
			return err
		}
	}

	if err := scanner.Err(); err != nil {
		log.Printf("Error while scanning historical file: %v", err)
		return err
	}

	elapsed := time.Since(startTime)
	appendLogf("Successfully sent %d historical book updates in %v (Rate: %.2f updates/sec). Last Virtual Time: %d ms",
		seq, elapsed, float64(seq)/elapsed.Seconds(), lastVirtualTime)

	// 5. Send EOF Event
	appendLogf("🏁 [Broker] End of file reached. Sending EOF event to Python client...")
	eofEvent := &pb.MarketEvent{
		Event: &pb.MarketEvent_Eof{
			Eof: &pb.EOFEvent{
				TotalFrames: seq,
				TimestampNs: uint64(lastVirtualTime * 1_000_000),
			},
		},
	}
	if err := stream.Send(eofEvent); err != nil {
		log.Printf("Failed to send EOF event: %v", err)
		return err
	}
	// Wait for final Python confirmation
	if _, err := stream.Recv(); err != nil {
		log.Printf("Failed to receive EOF confirmation: %v", err)
		return err
	}

	return nil
}

func (s *TestServer) SendTradeSignal(ctx context.Context, signal *pb.TradeSignal) (*pb.OrderState, error) {
	if signal.Action == pb.TradeSignal_CANCEL {
		ordersMu.Lock()
		order, found := activeOrders[signal.SignalId]
		if found {
			order.Filled = true
			delete(activeOrders, signal.SignalId)
			log.Printf("❌ [Broker] Cancelled simulated order %s", signal.SignalId)
		}
		ordersMu.Unlock()

		return &pb.OrderState{
			SignalId:    signal.SignalId,
			Symbol:      signal.Symbol,
			Status:      pb.OrderState_CANCELLED,
			Message:     "Order cancelled successfully.",
			TimestampNs: uint64(time.Now().UnixNano()),
		}, nil
	}

	action := "BUY"
	if signal.Action == pb.TradeSignal_SELL {
		action = "SELL"
	}
	log.Printf("⚡ [Broker] Received TradeSignal: SignalID=%s, Action=%s, Price=%.4f, Qty=%.4f",
		signal.SignalId, action, signal.Price, signal.Quantity)

	s.bookMu.Lock()
	book := s.book
	s.bookMu.Unlock()

	var volumeAhead float64 = 0
	if book != nil {
		bids, asks := book.GetSnapshot(100)
		if action == "BUY" {
			for _, b := range bids {
				if b.Price == signal.Price {
					volumeAhead = b.Quantity
					break
				}
			}
		} else {
			for _, a := range asks {
				if a.Price == signal.Price {
					volumeAhead = a.Quantity
					break
				}
			}
		}
	}

	orderID := signal.SignalId
	order := &SimulatedOrder{
		OrderID:     orderID,
		Symbol:      signal.Symbol,
		Side:        action,
		Price:       signal.Price,
		Qty:         signal.Quantity,
		VolumeAhead: volumeAhead,
		Filled:      false,
	}

	ordersMu.Lock()
	activeOrders[orderID] = order
	ordersMu.Unlock()

	log.Printf("📝 [Broker] Registered simulated order %s | Price=%.4f | Qty=%.4f | VolumeAhead=%.4f",
		orderID, order.Price, order.Qty, order.VolumeAhead)

	return &pb.OrderState{
		SignalId:    signal.SignalId,
		OrderId:     orderID,
		Symbol:      signal.Symbol,
		Status:      pb.OrderState_PENDING,
		Message:     "Order placed in queue.",
		TimestampNs: uint64(time.Now().UnixNano()),
	}, nil
}

func main() {
	mode := flag.String("mode", "backtest", "Execution mode (backtest or live)")
	filePath := flag.String("file", "../historicals/extracted/2026-05-26_AVNTUSDT_ob200.data", "Path to historical data file")
	flag.Parse()

	port := ":50051"
	lis, err := net.Listen("tcp", port)
	if err != nil {
		log.Fatalf("Failed to listen: %v", err)
	}

	// 150MB high capacity buffer settings
	maxMessageSize := 150 * 1024 * 1024

	grpcServer := grpc.NewServer(
		grpc.MaxSendMsgSize(maxMessageSize),
		grpc.MaxRecvMsgSize(maxMessageSize),
	)

	serverImpl := &TestServer{
		filePath: *filePath,
	}

	webHub := web.NewWebHub()
	webHub.Start()
	webHub.UpdateGlobalConfig(true, false)
	serverImpl.hub = webHub
	go web.StartServer(webHub, nil, "../frontend/dist")

	tradingMode := os.Getenv("TRADING_MODE")
	if tradingMode == "" {
		tradingMode = "spot"
	}

	defaultMakerFee := 0.0002
	defaultTakerFee := 0.00055
	if tradingMode == "spot" {
		defaultMakerFee = 0.001
		defaultTakerFee = 0.001
	}

	serverImpl.makerFeeRate = getEnvFloat64("MAKER_FEE_RATE", defaultMakerFee)
	serverImpl.takerFeeRate = getEnvFloat64("TAKER_FEE_RATE", defaultTakerFee)
	pb.RegisterTradingServiceServer(grpcServer, serverImpl)

	appendLogf("Starting Lock-Step Test gRPC Server on port %s in mode=%s and file=%s (tradingMode=%s, makerFee=%.6f, takerFee=%.6f)...",
		port, *mode, *filePath, tradingMode, serverImpl.makerFeeRate, serverImpl.takerFeeRate)
	if err := grpcServer.Serve(lis); err != nil {
		log.Fatalf("Failed to serve: %v", err)
	}
}

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"sync"
	"time"

	"google.golang.org/grpc"

	pb "github.com/lewisbernal/trading-bot/backend-go/grpc/trading"
	"github.com/lewisbernal/trading-bot/backend-go/lob"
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

type LatencyProfilerServer struct {
	pb.UnimplementedTradingServiceServer
	filePath  string
	statsMu   sync.Mutex
	latencies []float64 // Total tick-to-trade latencies in microseconds
}

func mapDeltaToMarketEvent(delta *pb.OrderBookDelta) *pb.MarketEvent {
	return &pb.MarketEvent{
		Event: &pb.MarketEvent_Delta{Delta: delta},
	}
}

func (s *LatencyProfilerServer) recordExchangeToSendLatency(exchangeEventNs, sendNs int64, seq uint64) {
	if exchangeEventNs <= 0 || sendNs < exchangeEventNs {
		return
	}

	latencyUs := float64(sendNs-exchangeEventNs) / 1000.0

	s.statsMu.Lock()
	s.latencies = append(s.latencies, latencyUs)
	count := len(s.latencies)
	var sum float64
	for _, l := range s.latencies {
		sum += l
	}
	avg := sum / float64(count)
	s.statsMu.Unlock()

	log.Printf("⏱️  Seq %d | Exchange->Send latency: %.1fµs (Avg: %.1fµs)", seq, latencyUs, avg)
}

func (s *LatencyProfilerServer) StreamMarketData(stream pb.TradingService_StreamMarketDataServer) error {
	symbol := "AVNTUSDT"
	var symbolMu sync.RWMutex

	firstReqCh := make(chan struct{}, 1)
	recvErrCh := make(chan error, 1)

	// Read-side goroutine for bidi protocol: captures subscriptions/commands.
	go func() {
		hasFirst := false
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
				symbolMu.Lock()
				symbol = req.Symbol
				symbolMu.Unlock()
				log.Printf("📩 Received stream subscription symbol=%s", req.Symbol)
			}

			if !hasFirst {
				hasFirst = true
				firstReqCh <- struct{}{}
			}
		}
	}()

	select {
	case <-firstReqCh:
		// Start replay after first client message.
	case recvErr := <-recvErrCh:
		if recvErr != nil {
			return recvErr
		}
		return nil
	case <-stream.Context().Done():
		return stream.Context().Err()
	}

	symbolMu.RLock()
	activeSymbol := symbol
	symbolMu.RUnlock()
	log.Printf("🏦 Starting throttled (10x speedup) historical replay for symbol: %s...", activeSymbol)

	file, err := os.Open(s.filePath)
	if err != nil {
		log.Printf("❌ Error opening historical file: %v", err)
		return err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	book := lob.NewOrderBook(activeSymbol)

	var firstTs int64 = 0
	var startReplay time.Time
	var seq uint64 = 0

	for scanner.Scan() {
		select {
		case <-stream.Context().Done():
			log.Printf("🔌 Client disconnected from market data stream")
			return stream.Context().Err()
		case recvErr := <-recvErrCh:
			if recvErr != nil {
				log.Printf("❌ Client request stream error: %v", recvErr)
				return recvErr
			}
			log.Printf("ℹ️ Client closed request side; continuing replay until completion")
			recvErrCh = nil
		default:
		}

		line := scanner.Bytes()
		var msg TestBybitData
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}

		// Throttling to simulate "normal speed" but speeded up 10x
		if firstTs == 0 {
			firstTs = msg.Ts
			startReplay = time.Now()
		} else {
			targetOffset := time.Duration(msg.Ts-firstTs) * time.Millisecond
			elapsed := time.Since(startReplay)

			// 10x speedup
			sleepTime := (targetOffset / 10) - elapsed
			if sleepTime > 0 {
				if sleepTime > 500*time.Millisecond {
					sleepTime = 10 * time.Millisecond
					firstTs = msg.Ts - 100
					startReplay = time.Now()
				}
				time.Sleep(sleepTime)
			}
		}

		isSnapshot := msg.Type == "snapshot"
		book.Update(msg.Data.Bids, msg.Data.Asks, isSnapshot)

		bids, asks := book.GetSnapshot(50)
		if len(bids) == 0 || len(asks) == 0 {
			continue
		}

		seq++
		nowNs := time.Now().UnixNano()
		exchangeEventNs := msg.Ts * 1_000_000
		delta := &pb.OrderBookDelta{
			Symbol:         activeSymbol,
			TimestampNs:    uint64(nowNs), // Stream emission timestamp
			Bids:           bids,
			Asks:           asks,
			SequenceNumber: seq,
		}

		event := mapDeltaToMarketEvent(delta)

		s.recordExchangeToSendLatency(exchangeEventNs, nowNs, seq)

		if err := stream.Send(event); err != nil {
			log.Printf("❌ gRPC stream send error: %v", err)
			return err
		}
	}

	if err := scanner.Err(); err != nil {
		return err
	}

	log.Printf("✅ Replay of historical data completed. Sent %d updates.", seq)
	return nil
}

func (s *LatencyProfilerServer) SendTradeSignal(ctx context.Context, signal *pb.TradeSignal) (*pb.OrderState, error) {
	goRecvTime := time.Now().UnixNano()

	var seqNum uint64
	var goSendTime int64
	var pythonRecvTime int64

	_, err := fmt.Sscanf(signal.SignalId, "%d:%d:%d", &seqNum, &goSendTime, &pythonRecvTime)
	if err != nil {
		return &pb.OrderState{
			SignalId:    signal.SignalId,
			Symbol:      signal.Symbol,
			Status:      pb.OrderState_FILLED,
			TimestampNs: uint64(time.Now().UnixNano()),
		}, nil
	}

	// Simulate internal execution processing delay
	time.Sleep(5 * time.Microsecond)
	goConfirmTime := time.Now().UnixNano()

	// Compute latencies in microseconds
	t1 := float64(pythonRecvTime-goSendTime) / 1000.0
	t2 := float64(int64(signal.TimestampNs)-pythonRecvTime) / 1000.0
	t3 := float64(goRecvTime-int64(signal.TimestampNs)) / 1000.0
	t4 := float64(goConfirmTime-goRecvTime) / 1000.0
	total := float64(goConfirmTime-goSendTime) / 1000.0

	s.statsMu.Lock()
	s.latencies = append(s.latencies, total)
	count := len(s.latencies)
	var sum float64
	for _, l := range s.latencies {
		sum += l
	}
	avg := sum / float64(count)
	s.statsMu.Unlock()

	log.Printf("⏱️  Seq %d | T1: %6.1fµs | T2: %6.1fµs | T3: %6.1fµs | T4: %6.1fµs | Total: %6.1fµs (Avg: %.1fµs)",
		seqNum, t1, t2, t3, t4, total, avg)

	return &pb.OrderState{
		SignalId:           signal.SignalId,
		OrderId:            fmt.Sprintf("perf_%d", seqNum),
		Symbol:             signal.Symbol,
		Status:             pb.OrderState_FILLED,
		AverageFilledPrice: signal.Price,
		FilledQuantity:     signal.Quantity,
		Message:            fmt.Sprintf("Latency profiling completed. Total: %.2f µs", total),
		TimestampNs:        uint64(goConfirmTime),
	}, nil
}

func main() {
	port := ":50051"
	lis, err := net.Listen("tcp", port)
	if err != nil {
		log.Fatalf("Failed to listen: %v", err)
	}

	maxMessageSize := 150 * 1024 * 1024
	grpcServer := grpc.NewServer(
		grpc.MaxSendMsgSize(maxMessageSize),
		grpc.MaxRecvMsgSize(maxMessageSize),
	)

	serverImpl := &LatencyProfilerServer{
		filePath: "../historicals/extracted/2026-05-26_AVNTUSDT_ob200.data",
	}
	pb.RegisterTradingServiceServer(grpcServer, serverImpl)

	log.Printf("🚀 Starting High-Resolution Latency Profiling Server on port %s...", port)
	if err := grpcServer.Serve(lis); err != nil {
		log.Fatalf("Failed to serve gRPC: %v", err)
	}
}

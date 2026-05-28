package main

import (
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/lewisbernal/trading-bot/backend-go/exchange"
	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

func main() {
	book := lob.NewOrderBook("AVNTUSDT")
	book.Update(
		[][]string{{"0.1538", "1584"}, {"0.1537", "1966.1"}}, // Bids
		[][]string{{"0.1540", "1909.5"}, {"0.1541", "2340.2"}}, // Asks
		true, // Snapshot
	)

	mock := exchange.NewMockExchange(book, ":8091")
	if err := mock.Start(); err != nil {
		log.Fatalf("Failed to start mock exchange: %v", err)
	}
	defer mock.Stop()

	log.Println("Mock Exchange running on :8091. Press Ctrl+C to exit.")
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	<-sigChan
	log.Println("Shutting down Mock Exchange...")
}

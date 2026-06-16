package execution

import (
	"os"
	"testing"
	"time"

	"github.com/lewisbernal/trading-bot/backend-go/exchange"
	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

func TestTrailingManagerBracketExecution(t *testing.T) {
	// Set custom TP, SL, and STD_THRESHOLD for testing
	os.Setenv("TRAILING_TP_PCT", "1.00")
	os.Setenv("TRAILING_SL_PCT", "0.50")
	os.Setenv("STD_THRESHOLD", "0.1")
	defer os.Unsetenv("TRAILING_TP_PCT")
	defer os.Unsetenv("TRAILING_SL_PCT")
	defer os.Unsetenv("STD_THRESHOLD")

	symbol := "AVNTUSDT"
	book := lob.NewOrderBook(symbol)
	
	// Add depth with a wall to trigger resistance
	book.Update([][]string{{"0.1000", "1000.0"}, {"0.0990", "10.0"}}, [][]string{{"0.1010", "1000.0"}, {"0.1020", "10.0"}}, true)

	// Create a simulated client
	client := exchange.NewBybitClient("", "", book, true)
	tm := NewTrailingManager(client, book)

	if tm.tpPct != 1.00 {
		t.Errorf("expected tpPct = 1.00, got %.2f", tm.tpPct)
	}
	if tm.slPct != 0.50 {
		t.Errorf("expected slPct = 0.50, got %.2f", tm.slPct)
	}

	parentOrderId := "parent_123"
	tm.AddTrail(parentOrderId, "BUY", 0.1000, 500.0, 0.005)

	active := tm.GetActiveTrails()
	if len(active) != 1 {
		t.Fatalf("expected 1 active trail, got %d", len(active))
	}
	trail := active[0]
	if trail.Filled != true {
		t.Errorf("expected trail.Filled = true (as client is simulated)")
	}
	if trail.TPOrderId != "" {
		t.Errorf("expected TPOrderId to be empty initially, got %s", trail.TPOrderId)
	}

	// Run loop once manually
	tm.Start()
	
	// Wait a moment for runLoop ticker to trigger and place the TP limit order and Stop Loss
	time.Sleep(300 * time.Millisecond)

	active = tm.GetActiveTrails()
	if len(active) != 1 {
		t.Fatalf("expected active trail to persist, got %d", len(active))
	}
	trail = active[0]
	if trail.TPOrderId == "" {
		t.Error("expected TP limit order to be placed and TPOrderId set")
	}

	expectedTPPrice := 0.1010
	if trail.TPPrice != expectedTPPrice {
		t.Errorf("expected TP Price = %.4f, got %.4f", expectedTPPrice, trail.TPPrice)
	}

	// Simulate price moving to SL (0.0990, which is below 0.1000 * (1 - 0.0050) = 0.0995)
	book.Update([][]string{{"0.0990", "500.0"}}, [][]string{{"0.0991", "500.0"}}, true)

	// Wait for ticker to run and trigger Stop Loss exit in simulated mode
	time.Sleep(300 * time.Millisecond)

	active = tm.GetActiveTrails()
	if len(active) != 0 {
		t.Errorf("expected trail to be cleared after hitting Stop Loss, but still got %d active", len(active))
	}
}

func TestTrailingManagerWSStatusUpdate(t *testing.T) {
	os.Setenv("STD_THRESHOLD", "0.1")
	defer os.Unsetenv("STD_THRESHOLD")

	symbol := "AVNTUSDT"
	book := lob.NewOrderBook(symbol)
	book.Update([][]string{{"0.1000", "1000.0"}, {"0.0990", "10.0"}}, [][]string{{"0.1010", "1000.0"}, {"0.1020", "10.0"}}, true)

	client := exchange.NewBybitClient("", "", book, true)
	tm := NewTrailingManager(client, book)

	parentOrderId := "parent_abc"
	tm.AddTrail(parentOrderId, "BUY", 0.1000, 500.0, 0.005)

	// TP Limit Order placement
	tm.Start()
	time.Sleep(300 * time.Millisecond)

	active := tm.GetActiveTrails()
	if len(active) != 1 {
		t.Fatalf("expected 1 active trail, got %d", len(active))
	}
	tpOrderId := active[0].TPOrderId

	// Mock WebSocket Filled message for the resting TP order
	tm.UpdateTrailStatus(tpOrderId, "Filled")

	active = tm.GetActiveTrails()
	if len(active) != 0 {
		t.Errorf("expected trail to be deleted after TP Order was filled, but got %d", len(active))
	}
}


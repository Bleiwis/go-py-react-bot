package exchange

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

func TestMockExchangePostOnlyRejection(t *testing.T) {
	// 1. Create a LOB with known bid/ask state
	book := lob.NewOrderBook("AVNTUSDT")
	book.Update(
		[][]string{{"0.1538", "1584"}, {"0.1537", "1966.1"}}, // Bids
		[][]string{{"0.1540", "1909.5"}, {"0.1541", "2340.2"}}, // Asks
		true, // Snapshot
	)

	// 2. Start the Mock Exchange
	mock := NewMockExchange(book, ":8091")
	if err := mock.Start(); err != nil {
		t.Fatalf("Failed to start mock exchange: %v", err)
	}
	defer mock.Stop()

	// Wait for server to fully start
	time.Sleep(200 * time.Millisecond)

	baseURL := "http://localhost:8091"

	// ─── Test 1: PostOnly BUY at price >= bestAsk → MUST BE REJECTED ───
	t.Run("PostOnly_Buy_Crosses_Spread_Rejected", func(t *testing.T) {
		// Buy at 0.1540 (= bestAsk) with PostOnly → crosses spread
		resp := placeTestOrder(t, baseURL, "Buy", "0.1540", "1000", "PostOnly")
		if resp.RetCode != 110007 {
			t.Errorf("Expected retCode 110007 (PostOnly rejection), got %d: %s", resp.RetCode, resp.RetMsg)
		} else {
			t.Logf("✅ Correctly rejected PostOnly Buy @ 0.1540 (bestAsk=0.1540): retCode=%d", resp.RetCode)
		}
	})

	// ─── Test 2: PostOnly BUY above bestAsk → MUST BE REJECTED ───
	t.Run("PostOnly_Buy_Above_Ask_Rejected", func(t *testing.T) {
		// Buy at 0.1545 (> bestAsk) with PostOnly → aggressive, must reject
		resp := placeTestOrder(t, baseURL, "Buy", "0.1545", "500", "PostOnly")
		if resp.RetCode != 110007 {
			t.Errorf("Expected retCode 110007, got %d: %s", resp.RetCode, resp.RetMsg)
		} else {
			t.Logf("✅ Correctly rejected PostOnly Buy @ 0.1545 (above bestAsk=0.1540): retCode=%d", resp.RetCode)
		}
	})

	// ─── Test 3: PostOnly BUY below bestAsk → MUST BE ACCEPTED ───
	t.Run("PostOnly_Buy_Below_Ask_Accepted", func(t *testing.T) {
		// Buy at 0.1538 (< bestAsk, resting on bid side) → maker order, accept
		resp := placeTestOrder(t, baseURL, "Buy", "0.1538", "200", "PostOnly")
		if resp.RetCode != 0 {
			t.Errorf("Expected retCode 0 (accepted), got %d: %s", resp.RetCode, resp.RetMsg)
		} else {
			t.Logf("✅ Correctly accepted PostOnly Buy @ 0.1538 (below bestAsk=0.1540): retCode=%d", resp.RetCode)
		}
	})

	// ─── Test 4: PostOnly SELL at price <= bestBid → MUST BE REJECTED ───
	t.Run("PostOnly_Sell_Crosses_Spread_Rejected", func(t *testing.T) {
		// Sell at 0.1538 (= bestBid) with PostOnly → crosses spread
		resp := placeTestOrder(t, baseURL, "Sell", "0.1538", "1000", "PostOnly")
		if resp.RetCode != 110007 {
			t.Errorf("Expected retCode 110007, got %d: %s", resp.RetCode, resp.RetMsg)
		} else {
			t.Logf("✅ Correctly rejected PostOnly Sell @ 0.1538 (bestBid=0.1538): retCode=%d", resp.RetCode)
		}
	})

	// ─── Test 5: PostOnly SELL above bestBid → MUST BE ACCEPTED ───
	t.Run("PostOnly_Sell_Above_Bid_Accepted", func(t *testing.T) {
		// Sell at 0.1540 (> bestBid, resting on ask side) → maker order, accept
		resp := placeTestOrder(t, baseURL, "Sell", "0.1540", "300", "PostOnly")
		if resp.RetCode != 0 {
			t.Errorf("Expected retCode 0 (accepted), got %d: %s", resp.RetCode, resp.RetMsg)
		} else {
			t.Logf("✅ Correctly accepted PostOnly Sell @ 0.1540 (above bestBid=0.1538): retCode=%d", resp.RetCode)
		}
	})

	// ─── Test 6: Non-PostOnly BUY above bestAsk → MUST BE ACCEPTED (no PostOnly guard) ───
	t.Run("GTC_Buy_Above_Ask_Accepted", func(t *testing.T) {
		// Buy at 0.1545 with GTC → aggressive but no PostOnly flag → passes through
		resp := placeTestOrder(t, baseURL, "Buy", "0.1545", "100", "GTC")
		if resp.RetCode != 0 {
			t.Errorf("Expected retCode 0 (accepted for non-PostOnly), got %d: %s", resp.RetCode, resp.RetMsg)
		} else {
			t.Logf("✅ Correctly accepted GTC Buy @ 0.1545 (no PostOnly restriction): retCode=%d", resp.RetCode)
		}
	})

	// ─── Validate Final Stats ───
	received, accepted, rejected, rejections := mock.GetStats()
	t.Logf("\n=== Mock Exchange Stats ===")
	t.Logf("Total Received:  %d", received)
	t.Logf("Total Accepted:  %d", accepted)
	t.Logf("Total Rejected:  %d", rejected)
	for _, r := range rejections {
		t.Logf("  🚫 %s", r)
	}

	if rejected != 3 {
		t.Errorf("Expected exactly 3 rejections, got %d", rejected)
	}
	if accepted != 3 {
		t.Errorf("Expected exactly 3 accepted, got %d", accepted)
	}
}

// placeTestOrder sends a simulated order to the mock exchange.
func placeTestOrder(t *testing.T, baseURL, side, price, qty, timeInForce string) bybitResponse {
	t.Helper()

	reqBody := map[string]interface{}{
		"category":    "linear",
		"symbol":      "AVNTUSDT",
		"side":        side,
		"orderType":   "Limit",
		"qty":         qty,
		"price":       price,
		"timeInForce": timeInForce,
	}

	bodyBytes, _ := json.Marshal(reqBody)
	resp, err := http.Post(
		fmt.Sprintf("%s/v5/order/create", baseURL),
		"application/json",
		bytes.NewBuffer(bodyBytes),
	)
	if err != nil {
		t.Fatalf("HTTP POST failed: %v", err)
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	var result bybitResponse
	if err := json.Unmarshal(respBytes, &result); err != nil {
		t.Fatalf("Failed to parse response: %v", err)
	}

	return result
}

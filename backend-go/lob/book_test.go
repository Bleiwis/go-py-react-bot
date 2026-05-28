package lob

import (
	"bufio"
	"encoding/json"
	"os"
	"strconv"
	"testing"
)

// BybitTestData matches the schema of unzipped historical JSON lines.
type BybitTestData struct {
	Topic string `json:"topic"`
	Type  string `json:"type"`
	Data  struct {
		Symbol string     `json:"s"`
		Bids   [][]string `json:"b"`
		Asks   [][]string `json:"a"`
	} `json:"data"`
}

func TestOrderBookReconstruction(t *testing.T) {
	filePath := "../../historicals/extracted/2026-05-26_AVNTUSDT_ob200.data"
	file, err := os.Open(filePath)
	if err != nil {
		t.Fatalf("Failed to open test data file: %v", err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	
	// Create order book instance
	ob := NewOrderBook("AVNTUSDT")

	var snapshotParsed bool
	var deltaCount int

	for scanner.Scan() {
		line := scanner.Bytes()
		var msg BybitTestData
		if err := json.Unmarshal(line, &msg); err != nil {
			t.Fatalf("Failed to parse JSON line: %v", err)
		}

		if msg.Type == "snapshot" {
			ob.Update(msg.Data.Bids, msg.Data.Asks, true)
			snapshotParsed = true
			t.Logf("LOB Snapshot loaded. Bids length: %d, Asks length: %d", len(ob.bids), len(ob.asks))
			continue
		}

		if msg.Type == "delta" && snapshotParsed {
			// Track deletion assertions: if a delta has "0" volume, assert it gets deleted
			for _, bid := range msg.Data.Bids {
				price, _ := strconv.ParseFloat(bid[0], 64)
				qty, _ := strconv.ParseFloat(bid[1], 64)
				
				ob.Update(msg.Data.Bids, nil, false)

				if qty == 0.0 {
					// Verify price level is deleted from bids map
					if _, exists := ob.bids[price]; exists {
						t.Errorf("Assertion failed: Bid price %f has quantity 0.0 but was NOT deleted from memory book!", price)
					}
				} else {
					// Verify price level exists with correct quantity
					if val, exists := ob.bids[price]; !exists || val != qty {
						t.Errorf("Assertion failed: Bid price %f quantity mismatch or level missing! Expected %f, got %f", price, qty, val)
					}
				}
			}

			for _, ask := range msg.Data.Asks {
				price, _ := strconv.ParseFloat(ask[0], 64)
				qty, _ := strconv.ParseFloat(ask[1], 64)

				ob.Update(nil, msg.Data.Asks, false)

				if qty == 0.0 {
					// Verify price level is deleted from asks map
					if _, exists := ob.asks[price]; exists {
						t.Errorf("Assertion failed: Ask price %f has quantity 0.0 but was NOT deleted from memory book!", price)
					}
				} else {
					// Verify price level exists with correct quantity
					if val, exists := ob.asks[price]; !exists || val != qty {
						t.Errorf("Assertion failed: Ask price %f quantity mismatch or level missing! Expected %f, got %f", price, qty, val)
					}
				}
			}

			deltaCount++
			if deltaCount >= 1000 {
				break
			}
		}
	}

	if err := scanner.Err(); err != nil {
		t.Fatalf("Scanner error: %v", err)
	}

	t.Logf("Successfully processed %d deltas.", deltaCount)

	// Retrieve top 5 bids and asks to compare
	topBids, topAsks := ob.GetSnapshot(5)
	t.Log("--- LOB Final State (Top 5 Bids & Asks) ---")
	for i := len(topAsks) - 1; i >= 0; i-- {
		t.Logf("ASK | Price: %.4f | Qty: %.2f", topAsks[i].Price, topAsks[i].Quantity)
	}
	t.Log("-------------------------------------------")
	for i := 0; i < len(topBids); i++ {
		t.Logf("BID | Price: %.4f | Qty: %.2f", topBids[i].Price, topBids[i].Quantity)
	}
}

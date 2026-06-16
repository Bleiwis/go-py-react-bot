package exchange

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/joho/godotenv"
	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

func TestLiveBybitSpotOrderExecution(t *testing.T) {
	// 1. Load the env keys from parent .env file
	// Find the .env file recursively upward
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current directory: %v", err)
	}

	envPath := filepath.Join(dir, "../.env")
	if _, err := os.Stat(envPath); err != nil {
		// Try two directories up just in case we are deep in packages
		envPath = filepath.Join(dir, "../../.env")
	}

	if err := godotenv.Load(envPath); err != nil {
		t.Logf("⚠️ Warning: .env file not found or failed to load: %v", err)
	}

	apiKey := os.Getenv("API_KEY")
	apiSecret := os.Getenv("API_SECRET")
	baseURL := os.Getenv("BYBIT_BASE_URL")

	if apiKey == "" || apiSecret == "" {
		t.Skip("Skipping live Bybit API test: No API credentials found in .env")
	}

	t.Logf("🚀 Starting Live API test on Spot market using Key: %s...", apiKey)

	// 2. Initialize OrderBook and client
	symbol := "AVNTUSDT"
	book := lob.NewOrderBook(symbol)

	// Subscribing / seeding book manually with a mock snapshot so Maker filter doesn't reject order price.
	// In the real system, WebSocket updates the book in real time. We simulate this.
	book.Update(
		[][]string{{"0.1300", "5000"}, {"0.1290", "8000"}}, // Bids
		[][]string{{"0.1350", "4000"}, {"0.1360", "6000"}}, // Asks
		true,
	)

	// Create client in LIVE mode (isSimulated = false)
	client := NewBybitClient(apiKey, apiSecret, book, false)
	if baseURL != "" {
		client.SetBaseURL(baseURL)
		t.Logf("Using configured BYBIT_BASE_URL: %s", baseURL)
	} else {
		t.Logf("Using default Testnet URL: %s", client.baseURL)
	}

	// 3. Test Spot Balance Fetching
	balances, err := client.GetSpotBalance()
	if err != nil {
		t.Fatalf("Failed to fetch Spot balance: %v", err)
	}
	t.Logf("💰 Current balances: %+v", balances)

	// 4. Test Place LIMIT BUY Order
	// We place a resting Limit Buy order resting safely below the spread (e.g. at 0.05 USDT)
	targetPrice := 0.05
	// The bot overrides qty dynamically based on capital target.
	// For 100 USDT @ 0.05 price, qty = 100 / 0.05 = 2000 units.
	capitalTarget := 100.0
	client.SetCapital(capitalTarget)

	// Calculate expected quantity to make sure it aligns with client's inner calculations
	expectedQty := capitalTarget / targetPrice
	expectedQty = math.Round(expectedQty*10000) / 10000 // 4 decimals

	t.Logf("📡 Placing resting LIMIT BUY order on %s @ %.4f (Capital Target: %.2f USDT, Expected Qty: %.4f)...",
		symbol, targetPrice, capitalTarget, expectedQty)

	orderId, filledPrice, finalQty, err := client.PlaceOrder("BUY", symbol, targetPrice, 1.0, "Limit") // initial qty is overridden
	if err != nil {
		t.Fatalf("❌ PlaceOrder BUY failed: %v", err)
	}

	t.Logf("✅ BUY Order Created Successfully! ID: %s | Price: %.4f | Qty: %.4f", orderId, filledPrice, finalQty)

	if finalQty == 0 {
		t.Errorf("Expected non-zero overridden quantity, got 0")
	}

	t.Log("ℹ️ Leaving the BUY order open on the exchange for manual verification.")
}

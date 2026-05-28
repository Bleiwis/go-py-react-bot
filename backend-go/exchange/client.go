package exchange

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

// GetSpotBalance consulta el saldo spot disponible en Bybit (solo USDT y símbolo base)
func (c *BybitClient) GetSpotBalance() (map[string]float64, error) {
	if c.isSimulated || c.apiKey == "" || c.apiKey == "8XGF7VQ5haGqDrcgU4" {
		return map[string]float64{
			"USDT": 10000.0,
			"BTC":  0.15,
		}, nil
	}

	endpoint := "/v5/account/wallet-balance"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "5000"

	queryString := "accountType=UNIFIED"
	signature := c.GenerateSignature(timestamp, recvWindow, queryString)

	req, _ := http.NewRequest("GET", c.baseURL+endpoint+"?"+queryString, nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-BAPI-API-KEY", c.apiKey)
	req.Header.Set("X-BAPI-SIGN", signature)
	req.Header.Set("X-BAPI-TIMESTAMP", timestamp)
	req.Header.Set("X-BAPI-RECV-WINDOW", recvWindow)

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	var respJSON map[string]interface{}
	if err := json.Unmarshal(respBytes, &respJSON); err != nil {
		return nil, err
	}

	retCode, _ := respJSON["retCode"].(float64)
	if retCode != 0 {
		return nil, fmt.Errorf("Bybit API error %d: %s", int(retCode), respJSON["retMsg"])
	}

	result, ok := respJSON["result"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("failed to parse balance response")
	}
	list, ok := result["list"].([]interface{})
	if !ok || len(list) == 0 {
		return nil, fmt.Errorf("no balance data found")
	}
	balances := make(map[string]float64)
	for _, acct := range list {
		acctMap, ok := acct.(map[string]interface{})
		if !ok {
			continue
		}
		coinArr, ok := acctMap["coin"].([]interface{})
		if !ok {
			continue
		}
		for _, coin := range coinArr {
			coinMap, ok := coin.(map[string]interface{})
			if !ok {
				continue
			}
			name, _ := coinMap["coin"].(string)
			availStr, _ := coinMap["availableToWithdraw"].(string)
			avail, _ := strconv.ParseFloat(availStr, 64)
			balances[name] = avail
		}
	}
	return balances, nil
}

// BybitClient manages private order placement and updates.
type BybitClient struct {
	apiKey      string
	apiSecret   string
	baseURL     string
	book        *lob.OrderBook
	isSimulated bool
	isStopped   bool
	capital     float64 // dynamic USDT capital target
	mu          sync.RWMutex
}

// NewBybitClient initializes the Bybit Client.
func NewBybitClient(apiKey, apiSecret string, book *lob.OrderBook, isSimulated bool) *BybitClient {
	// Use testnet URL as default for safety if not specified
	return &BybitClient{
		apiKey:      apiKey,
		apiSecret:   apiSecret,
		baseURL:     "https://api-testnet.bybit.com",
		book:        book,
		isSimulated: isSimulated,
		capital:     100.0, // default USDT capital size
	}
}

// SetBaseURL overrides the API base URL (e.g. to point at a local Mock Exchange).
func (c *BybitClient) SetBaseURL(url string) {
	c.baseURL = url
}

// SetCapital updates the USDT trading capital limit.
func (c *BybitClient) SetCapital(cap float64) {
	c.mu.Lock()
	c.capital = cap
	c.mu.Unlock()
}

// GetCapital retrieves the USDT trading capital limit.
func (c *BybitClient) GetCapital() float64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.capital
}

// GenerateSignature generates the HMAC-SHA256 signature required by Bybit V5 API.
func (c *BybitClient) GenerateSignature(timestamp, recvWindow, payload string) string {
	val := timestamp + c.apiKey + recvWindow + payload
	h := hmac.New(sha256.New, []byte(c.apiSecret))
	h.Write([]byte(val))
	return hex.EncodeToString(h.Sum(nil))
}

// PlaceOrder sends a signed order creation request to Bybit (or runs simulated fill).
func (c *BybitClient) PlaceOrder(side string, symbol string, price float64, qty float64) (string, float64, float64, error) {
	if c.isStopped {
		return "", 0.0, 0.0, fmt.Errorf("order execution blocked: bot is stopped (Emergency Stop Active)")
	}

	// Strict Maker filter: Check if order crosses the spread
	adjustedPrice, isModified, err := c.enforceMakerFilter(side, price)
	if err != nil {
		return "", 0.0, 0.0, fmt.Errorf("Maker Filter rejection: %v", err)
	}
	if isModified {
		log.Printf("⚠️ Maker Filter modified order price from %.2f to %.2f", price, adjustedPrice)
	}

	// Overwrite size dynamically if USDT capital target is specified
	c.mu.RLock()
	capUSDT := c.capital
	c.mu.RUnlock()
	if capUSDT > 0 && adjustedPrice > 0 {
		qty = capUSDT / adjustedPrice
		qtyStr := strconv.FormatFloat(qty, 'f', 4, 64)
		qty, _ = strconv.ParseFloat(qtyStr, 64)
		log.Printf("🤖 Overriding order size to %.4f based on USDT Capital = %.2f @ price = %.4f", qty, capUSDT, adjustedPrice)
	}

	orderId := fmt.Sprintf("ord_%d", time.Now().UnixNano())

	if c.isSimulated {
		log.Printf("[SIMULATOR] Placed PostOnly LIMIT %s %s order @ %.2f (Qty: %.4f) [ID: %s]",
			side, symbol, adjustedPrice, qty, orderId)
		return orderId, adjustedPrice, qty, nil
	}

	// Live API Execution
	endpoint := "/v5/order/create"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "5000"

	// Request structure for Bybit V5 limit order creation
	reqBody := map[string]interface{}{
		"category":    "linear",
		"symbol":      symbol,
		"side":        side,
		"orderType":   "Limit",
		"qty":         strconv.FormatFloat(qty, 'f', 4, 64),
		"price":       strconv.FormatFloat(adjustedPrice, 'f', 2, 64),
		"timeInForce": "PostOnly", // strict maker
	}

	bodyBytes, _ := json.Marshal(reqBody)
	signature := c.GenerateSignature(timestamp, recvWindow, string(bodyBytes))

	req, _ := http.NewRequest("POST", c.baseURL+endpoint, bytes.NewBuffer(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-BAPI-API-KEY", c.apiKey)
	req.Header.Set("X-BAPI-SIGN", signature)
	req.Header.Set("X-BAPI-TIMESTAMP", timestamp)
	req.Header.Set("X-BAPI-RECV-WINDOW", recvWindow)

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0.0, 0.0, err
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	var respJSON map[string]interface{}
	if err := json.Unmarshal(respBytes, &respJSON); err != nil {
		return "", 0.0, 0.0, err
	}

	retCode, _ := respJSON["retCode"].(float64)
	if retCode != 0 {
		return "", 0.0, 0.0, fmt.Errorf("Bybit API error %d: %s", int(retCode), respJSON["retMsg"])
	}

	result, ok := respJSON["result"].(map[string]interface{})
	if !ok {
		return "", 0.0, 0.0, fmt.Errorf("failed to parse order creation response")
	}

	apiOrderId, _ := result["orderId"].(string)
	return apiOrderId, adjustedPrice, qty, nil
}

// enforceMakerFilter ensures limit orders do not cross the spread.
func (c *BybitClient) enforceMakerFilter(side string, price float64) (float64, bool, error) {
	bids, asks := c.book.GetSnapshot(1)
	if len(bids) == 0 || len(asks) == 0 {
		// Book is empty, cannot validate. Fall back to requested price.
		return price, false, nil
	}

	bestBid := bids[0].Price
	bestAsk := asks[0].Price

	if side == "BUY" || side == "Buy" {
		// Buy order price cannot be >= Best Ask or it will execute as Taker (crossing spread)
		if price >= bestAsk {
			// Adjust to Best Bid (or fractionally below Best Ask)
			adjusted := bestBid
			return adjusted, true, nil
		}
	} else {
		// Sell order price cannot be <= Best Bid or it will execute as Taker
		if price <= bestBid {
			adjusted := bestAsk
			return adjusted, true, nil
		}
	}

	return price, false, nil
}

// AmendOrder updates an existing limit order price or quantity (Cancel/Replace).
func (c *BybitClient) AmendOrder(orderId string, symbol string, newPrice float64, qty float64) error {
	if c.isSimulated {
		log.Printf("[SIMULATOR] Amending order %s to new price %.2f", orderId, newPrice)
		return nil
	}

	endpoint := "/v5/order/amend"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "5000"

	reqBody := map[string]interface{}{
		"category": "linear",
		"symbol":   symbol,
		"orderId":  orderId,
		"price":    strconv.FormatFloat(newPrice, 'f', 2, 64),
		"qty":      strconv.FormatFloat(qty, 'f', 4, 64),
	}

	bodyBytes, _ := json.Marshal(reqBody)
	signature := c.GenerateSignature(timestamp, recvWindow, string(bodyBytes))

	req, _ := http.NewRequest("POST", c.baseURL+endpoint, bytes.NewBuffer(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-BAPI-API-KEY", c.apiKey)
	req.Header.Set("X-BAPI-SIGN", signature)
	req.Header.Set("X-BAPI-TIMESTAMP", timestamp)
	req.Header.Set("X-BAPI-RECV-WINDOW", recvWindow)

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	var respJSON map[string]interface{}
	if err := json.Unmarshal(respBytes, &respJSON); err != nil {
		return err
	}

	retCode, _ := respJSON["retCode"].(float64)
	if retCode != 0 {
		return fmt.Errorf("Bybit API error %d: %s", int(retCode), respJSON["retMsg"])
	}

	return nil
}

// CancelAllOrders cancels all active limit orders for a given symbol.
func (c *BybitClient) CancelAllOrders(symbol string) error {
	if c.isSimulated {
		log.Printf("[SIMULATOR] Cancelled all active orders for %s", symbol)
		return nil
	}

	endpoint := "/v5/order/cancel-all"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "5000"

	reqBody := map[string]interface{}{
		"category": "linear",
		"symbol":   symbol,
	}

	bodyBytes, _ := json.Marshal(reqBody)
	signature := c.GenerateSignature(timestamp, recvWindow, string(bodyBytes))

	req, _ := http.NewRequest("POST", c.baseURL+endpoint, bytes.NewBuffer(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-BAPI-API-KEY", c.apiKey)
	req.Header.Set("X-BAPI-SIGN", signature)
	req.Header.Set("X-BAPI-TIMESTAMP", timestamp)
	req.Header.Set("X-BAPI-RECV-WINDOW", recvWindow)

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	var respJSON map[string]interface{}
	if err := json.Unmarshal(respBytes, &respJSON); err != nil {
		return err
	}

	retCode, _ := respJSON["retCode"].(float64)
	if retCode != 0 {
		return fmt.Errorf("Bybit API error %d: %s", int(retCode), respJSON["retMsg"])
	}

	return nil
}

// PlaceEmergencyStopMarket sends a signed reduceOnly market order to close a position immediately.
func (c *BybitClient) PlaceEmergencyStopMarket(symbol string, side string, qty float64) (string, error) {
	orderId := fmt.Sprintf("emerg_mkt_%d", time.Now().UnixNano())

	if c.isSimulated {
		log.Printf("[SIMULATOR] 🚨 EMERGENCY STOP_MARKET (%s, reduceOnly) order placed for %s [Qty: %.4f] [ID: %s]",
			side, symbol, qty, orderId)
		return orderId, nil
	}

	endpoint := "/v5/order/create"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "5000"

	reqBody := map[string]interface{}{
		"category":   "linear",
		"symbol":     symbol,
		"side":       side,
		"orderType":  "Market",
		"qty":        strconv.FormatFloat(qty, 'f', 4, 64),
		"reduceOnly": true,
	}

	bodyBytes, _ := json.Marshal(reqBody)
	signature := c.GenerateSignature(timestamp, recvWindow, string(bodyBytes))

	req, _ := http.NewRequest("POST", c.baseURL+endpoint, bytes.NewBuffer(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-BAPI-API-KEY", c.apiKey)
	req.Header.Set("X-BAPI-SIGN", signature)
	req.Header.Set("X-BAPI-TIMESTAMP", timestamp)
	req.Header.Set("X-BAPI-RECV-WINDOW", recvWindow)

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	var respJSON map[string]interface{}
	if err := json.Unmarshal(respBytes, &respJSON); err != nil {
		return "", err
	}

	retCode, _ := respJSON["retCode"].(float64)
	if retCode != 0 {
		return "", fmt.Errorf("Bybit API error %d: %s", int(retCode), respJSON["retMsg"])
	}

	result, ok := respJSON["result"].(map[string]interface{})
	if !ok {
		return "", fmt.Errorf("failed to parse emergency order response")
	}

	apiOrderId, _ := result["orderId"].(string)
	return apiOrderId, nil
}

// SetSimulated enables or disables simulation mode dynamically.
func (c *BybitClient) SetSimulated(sim bool) {
	c.mu.Lock()
	c.isSimulated = sim
	c.mu.Unlock()
}

// SetStopped enables or disables order placement dynamically.
func (c *BybitClient) SetStopped(stopped bool) {
	c.mu.Lock()
	c.isStopped = stopped
	c.mu.Unlock()
}

// IsSimulated checks if client is running in simulation mode.
func (c *BybitClient) IsSimulated() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.isSimulated
}

// IsStopped checks if client trading execution is stopped.
func (c *BybitClient) IsStopped() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.isStopped
}

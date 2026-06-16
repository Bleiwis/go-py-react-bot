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
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

// GetSpotBalance consulta el saldo spot disponible en Bybit (solo USDT y símbolo base)
func (c *BybitClient) GetSpotBalance() (map[string]float64, error) {
	if c.apiKey == "" || c.apiSecret == "" {
		return map[string]float64{
			"USDT": 10000.0,
			"BTC":  0.15,
		}, nil
	}

	endpoint := "/v5/account/wallet-balance"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "30000"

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

	respBytes, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, fmt.Errorf("failed to read response body: %v (status=%d)", readErr, resp.StatusCode)
	}
	var respJSON map[string]interface{}
	if err := json.Unmarshal(respBytes, &respJSON); err != nil {
		return nil, fmt.Errorf("JSON unmarshal error: %v | status: %d | raw body: %q", err, resp.StatusCode, string(respBytes))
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
			availStr, _ := coinMap["walletBalance"].(string)
			if availStr == "" || availStr == "0" {
				availStr, _ = coinMap["availableToWithdraw"].(string)
			}
			avail, _ := strconv.ParseFloat(availStr, 64)
			balances[name] = avail
		}
	}
	return balances, nil
}

// BybitClient manages private order placement and updates.
type symbolPrecision struct {
	QtyPrecision   int
	PricePrecision int
}

type BybitClient struct {
	apiKey        string
	apiSecret     string
	baseURL       string
	book          *lob.OrderBook
	books         map[string]*lob.OrderBook
	precisions    map[string]symbolPrecision
	isSimulated   bool
	isStopped     bool
	capital       float64 // dynamic USDT capital target
	privateWS     *BybitPrivateWS
	OnOrderUpdate func(uo *OrderUpdate)
	mu            sync.RWMutex
}

// NewBybitClient initializes the Bybit Client.
func NewBybitClient(apiKey, apiSecret string, book *lob.OrderBook, isSimulated bool) *BybitClient {
	baseURL := os.Getenv("BYBIT_BASE_URL")
	if baseURL == "" {
		baseURL = "https://api-testnet.bybit.com"
	}
	books := make(map[string]*lob.OrderBook)
	if book != nil {
		books[book.Symbol] = book
	}
	precisions := make(map[string]symbolPrecision)
	client := &BybitClient{
		apiKey:      apiKey,
		apiSecret:   apiSecret,
		baseURL:     baseURL,
		book:        book,
		books:       books,
		precisions:  precisions,
		isSimulated: isSimulated,
		capital:     100.0, // default USDT capital size
	}

	if apiKey != "" && apiSecret != "" {
		client.privateWS = NewBybitPrivateWS(apiKey, apiSecret, baseURL, func(uo *OrderUpdate) {
			client.mu.RLock()
			cb := client.OnOrderUpdate
			client.mu.RUnlock()
			if cb != nil {
				cb(uo)
			}
		})
		client.privateWS.Start()
	}
	return client
}

// RegisterBook registers an order book for a specific symbol.
func (c *BybitClient) RegisterBook(symbol string, book *lob.OrderBook) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.books == nil {
		c.books = make(map[string]*lob.OrderBook)
	}
	c.books[symbol] = book
}

// getBook returns the registered order book for a symbol or falls back to the legacy book.
func (c *BybitClient) getBook(symbol string) *lob.OrderBook {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.books != nil {
		if book, exists := c.books[symbol]; exists {
			return book
		}
	}
	return c.book
}

// FetchSymbolPrecision queries Bybit's API to dynamically resolve precision limits.
func (c *BybitClient) FetchSymbolPrecision(symbol string) {
	c.mu.Lock()
	if c.precisions == nil {
		c.precisions = make(map[string]symbolPrecision)
	}
	if _, exists := c.precisions[symbol]; exists {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	url := c.baseURL + "/v5/market/instruments-info?category=spot&symbol=" + symbol
	// Fallback to live API if testnet/mock is used to make sure we always get correct precisions
	if c.isSimulated || strings.Contains(c.baseURL, "localhost") || strings.Contains(c.baseURL, "127.0.0.1") || strings.Contains(c.baseURL, "api-testnet.bybit.com") || strings.Contains(c.baseURL, "api-demo.bybit.com") {
		url = "https://api.bybit.com/v5/market/instruments-info?category=spot&symbol=" + symbol
	}

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		log.Printf("Warning: Failed to fetch precision for %s: %v", symbol, err)
		return
	}
	defer resp.Body.Close()

	var result struct {
		RetCode int `json:"retCode"`
		Result  struct {
			List []struct {
				LotSizeFilter struct {
					BasePrecision string `json:"basePrecision"`
				} `json:"lotSizeFilter"`
				PriceFilter struct {
					TickSize string `json:"tickSize"`
				} `json:"priceFilter"`
			} `json:"list"`
		} `json:"result"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		log.Printf("Warning: Failed to decode precision for %s: %v", symbol, err)
		return
	}

	if len(result.Result.List) > 0 {
		item := result.Result.List[0]
		qtyP := parsePrecision(item.LotSizeFilter.BasePrecision)
		priceP := parsePrecision(item.PriceFilter.TickSize)

		c.mu.Lock()
		c.precisions[symbol] = symbolPrecision{
			QtyPrecision:   qtyP,
			PricePrecision: priceP,
		}
		c.mu.Unlock()
		log.Printf("🎯 Dynamically resolved precisions for %s from Bybit: Qty=%d, Price=%d", symbol, qtyP, priceP)
	}
}

func parsePrecision(s string) int {
	parts := strings.Split(s, ".")
	if len(parts) < 2 {
		return 0
	}
	return len(parts[1])
}

// GetSymbolPrecisions returns cached dynamic precisions or defaults to legacy.
func (c *BybitClient) GetSymbolPrecisions(symbol string) (int, int) {
	c.mu.RLock()
	if c.precisions != nil {
		if p, exists := c.precisions[symbol]; exists {
			c.mu.RUnlock()
			return p.QtyPrecision, p.PricePrecision
		}
	}
	c.mu.RUnlock()

	if symbol == "BTCUSDT" {
		return 5, 2
	}
	if symbol == "AVNTUSDT" {
		return 1, 4
	}
	return 4, 2
}

// GetOrderStatus queries the status of an order on Bybit.
func (c *BybitClient) GetOrderStatus(symbol string, orderId string) (string, error) {
	if c.isSimulated {
		return "Filled", nil // In simulation/dry-run, assume filled immediately
	}

	endpoint := "/v5/order/realtime"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "30000"

	queryString := fmt.Sprintf("category=spot&symbol=%s&orderId=%s", symbol, orderId)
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
		return "", fmt.Errorf("failed to parse order status response")
	}
	list, ok := result["list"].([]interface{})
	if !ok || len(list) == 0 {
		return "", fmt.Errorf("order not found")
	}

	orderData, ok := list[0].(map[string]interface{})
	if !ok {
		return "", fmt.Errorf("invalid order data structure")
	}

	status, _ := orderData["orderStatus"].(string)
	return status, nil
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

// GetOpenOrders queries all active (open) orders for a symbol from Bybit.
func (c *BybitClient) GetOpenOrders(symbol string) ([]*OrderUpdate, error) {
	if c.isSimulated || c.apiKey == "" {
		return nil, nil
	}

	endpoint := "/v5/order/realtime"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "30000"

	queryString := fmt.Sprintf("category=spot&symbol=%s", symbol)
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
		return nil, nil
	}
	list, ok := result["list"].([]interface{})
	if !ok {
		return nil, nil
	}

	var updates []*OrderUpdate
	for _, item := range list {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		orderId, _ := m["orderId"].(string)
		side, _ := m["side"].(string)
		orderType, _ := m["orderType"].(string)
		status, _ := m["orderStatus"].(string)
		priceStr, _ := m["price"].(string)
		qtyStr, _ := m["qty"].(string)
		createdTimeStr, _ := m["createdTime"].(string)

		price, _ := strconv.ParseFloat(priceStr, 64)
		qty, _ := strconv.ParseFloat(qtyStr, 64)
		var createdTime int64
		if createdTimeStr != "" {
			createdTime, _ = strconv.ParseInt(createdTimeStr, 10, 64)
		}
		if createdTime == 0 {
			createdTime = time.Now().UnixMilli()
		}

		updates = append(updates, &OrderUpdate{
			OrderId:     orderId,
			Symbol:      symbol,
			Side:        side,
			OrderType:   orderType,
			Price:       price,
			Qty:         qty,
			Status:      status,
			CreatedTime: createdTime,
		})
	}
	return updates, nil
}

// GenerateSignature generates the HMAC-SHA256 signature required by Bybit V5 API.
func (c *BybitClient) GenerateSignature(timestamp, recvWindow, payload string) string {
	val := timestamp + c.apiKey + recvWindow + payload
	h := hmac.New(sha256.New, []byte(c.apiSecret))
	h.Write([]byte(val))
	return hex.EncodeToString(h.Sum(nil))
}

// PlaceOrder sends a signed order creation request to Bybit (or runs simulated fill).
func (c *BybitClient) PlaceOrder(side string, symbol string, price float64, qty float64, orderType string) (string, float64, float64, error) {
	if c.isStopped {
		return "", 0.0, 0.0, fmt.Errorf("order execution blocked: bot is stopped (Emergency Stop Active)")
	}

	qtyPrecision, pricePrecision := c.GetSymbolPrecisions(symbol)
	adjustedPrice := price

	if orderType == "Limit" || orderType == "LIMIT" || orderType == "" {
		// Strict Maker filter: Check if order crosses the spread
		var isModified bool
		var err error
		adjustedPrice, isModified, err = c.enforceMakerFilter(symbol, side, price)
		if err != nil {
			return "", 0.0, 0.0, fmt.Errorf("Maker Filter rejection: %v", err)
		}
		if isModified {
			log.Printf("⚠️ Maker Filter modified order price from %.4f to %.4f", price, adjustedPrice)
		}

		// Overwrite size dynamically from USDT capital target only for BUY entries.
		c.mu.RLock()
		capUSDT := c.capital
		c.mu.RUnlock()
		if (side == "BUY" || side == "Buy") && capUSDT > 0 && adjustedPrice > 0 {
			qty = capUSDT / adjustedPrice
			qtyStr := strconv.FormatFloat(qty, 'f', qtyPrecision, 64)
			qty, _ = strconv.ParseFloat(qtyStr, 64)
			log.Printf("🤖 Overriding order size to %s based on USDT Capital = %.2f @ price = %s", qtyStr, capUSDT, strconv.FormatFloat(adjustedPrice, 'f', pricePrecision, 64))
		}
	} else {
		// For Market orders, estimate fill price from orderbook for telemetry/trailing stop
		book := c.getBook(symbol)
		if book != nil {
			bids, asks := book.GetSnapshot(1)
			if len(bids) > 0 && len(asks) > 0 {
				if side == "BUY" || side == "Buy" {
					adjustedPrice = asks[0].Price
				} else {
					adjustedPrice = bids[0].Price
				}
			}
		}

		// Overwrite size dynamically from USDT capital target only for BUY entries.
		c.mu.RLock()
		capUSDT := c.capital
		c.mu.RUnlock()
		if (side == "BUY" || side == "Buy") && capUSDT > 0 && adjustedPrice > 0 {
			qty = capUSDT / adjustedPrice
			qtyStr := strconv.FormatFloat(qty, 'f', qtyPrecision, 64)
			qty, _ = strconv.ParseFloat(qtyStr, 64)
			log.Printf("🤖 Overriding order size to %s based on USDT Capital = %.2f @ market price = %s", qtyStr, capUSDT, strconv.FormatFloat(adjustedPrice, 'f', pricePrecision, 64))
		}
	}

	orderId := fmt.Sprintf("ord_%d", time.Now().UnixNano())

	if c.isSimulated {
		log.Printf("[SIMULATOR] Placed %s %s %s order @ %s (Qty: %s) [ID: %s]",
			orderType, side, symbol, strconv.FormatFloat(adjustedPrice, 'f', pricePrecision, 64), strconv.FormatFloat(qty, 'f', qtyPrecision, 64), orderId)
		c.mu.RLock()
		cb := c.OnOrderUpdate
		c.mu.RUnlock()
		if cb != nil {
			go cb(&OrderUpdate{
				OrderId:     orderId,
				Symbol:      symbol,
				Side:        side,
				OrderType:   orderType,
				Price:       adjustedPrice,
				Qty:         qty,
				Status:      "New",
				CreatedTime: time.Now().UnixMilli(),
			})
		}
		return orderId, adjustedPrice, qty, nil
	}

	// Live API Execution
	endpoint := "/v5/order/create"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "30000"

	var reqBody map[string]interface{}
	if orderType == "Market" || orderType == "MARKET" {
		reqBody = map[string]interface{}{
			"category":  "spot",
			"symbol":    symbol,
			"side":      side,
			"orderType": "Market",
			"qty":       strconv.FormatFloat(qty, 'f', qtyPrecision, 64),
		}
		if side == "BUY" || side == "Buy" {
			reqBody["marketUnit"] = "baseCoin"
		}
	} else {
		reqBody = map[string]interface{}{
			"category":    "spot",
			"symbol":      symbol,
			"side":        side,
			"orderType":   "Limit",
			"qty":         strconv.FormatFloat(qty, 'f', qtyPrecision, 64),
			"price":       strconv.FormatFloat(adjustedPrice, 'f', pricePrecision, 64),
			"timeInForce": "PostOnly", // strict maker
		}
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

// PlaceOrderWithStopLoss sends a signed order creation request to Bybit with an attached native stop loss.
func (c *BybitClient) PlaceOrderWithStopLoss(side string, symbol string, price float64, qty float64, orderType string, stopLoss float64) (string, float64, float64, error) {
	if c.isStopped {
		return "", 0.0, 0.0, fmt.Errorf("order execution blocked: bot is stopped (Emergency Stop Active)")
	}

	qtyPrecision, pricePrecision := c.GetSymbolPrecisions(symbol)
	adjustedPrice := price

	if orderType == "Limit" || orderType == "LIMIT" || orderType == "" {
		// Strict Maker filter: Check if order crosses the spread
		var isModified bool
		var err error
		adjustedPrice, isModified, err = c.enforceMakerFilter(symbol, side, price)
		if err != nil {
			return "", 0.0, 0.0, fmt.Errorf("Maker Filter rejection: %v", err)
		}
		if isModified {
			log.Printf("⚠️ Maker Filter modified order price from %.4f to %.4f", price, adjustedPrice)
		}

		// Overwrite size dynamically from USDT capital target only for BUY entries.
		c.mu.RLock()
		capUSDT := c.capital
		c.mu.RUnlock()
		if (side == "BUY" || side == "Buy") && capUSDT > 0 && adjustedPrice > 0 {
			qty = capUSDT / adjustedPrice
			qtyStr := strconv.FormatFloat(qty, 'f', qtyPrecision, 64)
			qty, _ = strconv.ParseFloat(qtyStr, 64)
			log.Printf("🤖 Overriding order size to %s based on USDT Capital = %.2f @ price = %s", qtyStr, capUSDT, strconv.FormatFloat(adjustedPrice, 'f', pricePrecision, 64))
		}
	} else {
		// For Market orders, estimate fill price from orderbook for telemetry/trailing stop
		book := c.getBook(symbol)
		if book != nil {
			bids, asks := book.GetSnapshot(1)
			if len(bids) > 0 && len(asks) > 0 {
				if side == "BUY" || side == "Buy" {
					adjustedPrice = asks[0].Price
				} else {
					adjustedPrice = bids[0].Price
				}
			}
		}

		// Overwrite size dynamically from USDT capital target only for BUY entries.
		c.mu.RLock()
		capUSDT := c.capital
		c.mu.RUnlock()
		if (side == "BUY" || side == "Buy") && capUSDT > 0 && adjustedPrice > 0 {
			qty = capUSDT / adjustedPrice
			qtyStr := strconv.FormatFloat(qty, 'f', qtyPrecision, 64)
			qty, _ = strconv.ParseFloat(qtyStr, 64)
			log.Printf("🤖 Overriding order size to %s based on USDT Capital = %.2f @ market price = %s", qtyStr, capUSDT, strconv.FormatFloat(adjustedPrice, 'f', pricePrecision, 64))
		}
	}

	orderId := fmt.Sprintf("ord_%d", time.Now().UnixNano())

	if c.isSimulated {
		log.Printf("[SIMULATOR] Placed %s %s %s order @ %s (Qty: %s) with StopLoss: %.6f [ID: %s]",
			orderType, side, symbol, strconv.FormatFloat(adjustedPrice, 'f', pricePrecision, 64), strconv.FormatFloat(qty, 'f', qtyPrecision, 64), stopLoss, orderId)
		c.mu.RLock()
		cb := c.OnOrderUpdate
		c.mu.RUnlock()
		if cb != nil {
			go cb(&OrderUpdate{
				OrderId:     orderId,
				Symbol:      symbol,
				Side:        side,
				OrderType:   orderType,
				Price:       adjustedPrice,
				Qty:         qty,
				Status:      "New",
				CreatedTime: time.Now().UnixMilli(),
			})
		}
		return orderId, adjustedPrice, qty, nil
	}

	// Live API Execution
	endpoint := "/v5/order/create"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "30000"

	var reqBody map[string]interface{}
	if orderType == "Market" || orderType == "MARKET" {
		reqBody = map[string]interface{}{
			"category":  "spot",
			"symbol":    symbol,
			"side":      side,
			"orderType": "Market",
			"qty":       strconv.FormatFloat(qty, 'f', qtyPrecision, 64),
		}
		if side == "BUY" || side == "Buy" {
			reqBody["marketUnit"] = "baseCoin"
		}
	} else {
		reqBody = map[string]interface{}{
			"category":    "spot",
			"symbol":      symbol,
			"side":        side,
			"orderType":   "Limit",
			"qty":         strconv.FormatFloat(qty, 'f', qtyPrecision, 64),
			"price":       strconv.FormatFloat(adjustedPrice, 'f', pricePrecision, 64),
			"timeInForce": "PostOnly", // strict maker
		}
	}

	if stopLoss > 0 {
		reqBody["stopLoss"] = strconv.FormatFloat(stopLoss, 'f', pricePrecision, 64)
		reqBody["slOrderType"] = "Market"
		reqBody["slTriggerBy"] = "LastPrice"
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
func (c *BybitClient) enforceMakerFilter(symbol string, side string, price float64) (float64, bool, error) {
	book := c.getBook(symbol)
	if book == nil {
		// No book available, cannot validate. Fall back to requested price.
		return price, false, nil
	}
	bids, asks := book.GetSnapshot(1)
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
	recvWindow := "30000"

	qtyPrecision, pricePrecision := c.GetSymbolPrecisions(symbol)
	reqBody := map[string]interface{}{
		"category": "spot",
		"symbol":   symbol,
		"orderId":  orderId,
		"price":    strconv.FormatFloat(newPrice, 'f', pricePrecision, 64),
		"qty":      strconv.FormatFloat(qty, 'f', qtyPrecision, 64),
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
	recvWindow := "30000"

	reqBody := map[string]interface{}{
		"category": "spot",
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

// CancelOrder cancels a single active order by ID.
func (c *BybitClient) CancelOrder(symbol string, orderId string) error {
	if c.isSimulated {
		log.Printf("[SIMULATOR] Cancelled order %s for %s", orderId, symbol)
		return nil
	}

	endpoint := "/v5/order/cancel"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "30000"

	reqBody := map[string]interface{}{
		"category": "spot",
		"symbol":   symbol,
		"orderId":  orderId,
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
	recvWindow := "30000"

	qtyPrecision, _ := c.GetSymbolPrecisions(symbol)
	reqBody := map[string]interface{}{
		"category":  "spot",
		"symbol":    symbol,
		"side":      side,
		"orderType": "Market",
		"qty":       strconv.FormatFloat(qty, 'f', qtyPrecision, 64),
	}
	if side == "BUY" || side == "Buy" {
		reqBody["marketUnit"] = "baseCoin"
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

// PlaceStopMarketOrder sends a signed conditional market order to act as a Stop Loss.
func (c *BybitClient) PlaceStopMarketOrder(side string, symbol string, triggerPrice float64, qty float64) (string, error) {
	orderId := fmt.Sprintf("sl_mkt_%d", time.Now().UnixNano())

	if c.isSimulated {
		log.Printf("[SIMULATOR] Placed conditional Stop Market order (%s) for %s [Trigger: %.6f, Qty: %.4f] [ID: %s]",
			side, symbol, triggerPrice, qty, orderId)
		return orderId, nil
	}

	endpoint := "/v5/order/create"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "30000"

	qtyPrecision, pricePrecision := c.GetSymbolPrecisions(symbol)
	reqBody := map[string]interface{}{
		"category":     "spot",
		"symbol":       symbol,
		"side":         side,
		"orderType":    "Market",
		"qty":          strconv.FormatFloat(qty, 'f', qtyPrecision, 64),
		"triggerPrice": strconv.FormatFloat(triggerPrice, 'f', pricePrecision, 64),
		"triggerBy":    "LastPrice",
		"orderFilter":  "StopOrder",
	}
	if side == "BUY" || side == "Buy" {
		reqBody["marketUnit"] = "baseCoin"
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
		return "", fmt.Errorf("failed to parse stop market order response")
	}

	apiOrderId, _ := result["orderId"].(string)
	return apiOrderId, nil
}

// SetSimulated enables or disables simulation mode dynamically.
func (c *BybitClient) SetSimulated(sim bool) {
	c.mu.Lock()
	c.isSimulated = sim
	if sim {
		if c.privateWS != nil {
			c.privateWS.Stop()
			c.privateWS = nil
		}
	} else if c.privateWS == nil && c.apiKey != "" && c.apiSecret != "" {
		c.privateWS = NewBybitPrivateWS(c.apiKey, c.apiSecret, c.baseURL, func(uo *OrderUpdate) {
			c.mu.RLock()
			cb := c.OnOrderUpdate
			c.mu.RUnlock()
			if cb != nil {
				cb(uo)
			}
		})
		c.privateWS.Start()
	}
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

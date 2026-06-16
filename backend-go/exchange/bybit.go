package exchange

import (
	"encoding/json"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lewisbernal/trading-bot/backend-go/lob"
)

// Read depth from environment or default to 50
func getOrderbookDepth() string {
	depth := "50"
	if envDepth := os.Getenv("ORDERBOOK_DEPTH"); envDepth != "" {
		if envDepth == "1" || envDepth == "50" || envDepth == "200" || envDepth == "1000" {
			depth = envDepth
		}
	}
	return depth
}

// BybitMessage matches the schema of Bybit V5 public orderbook messages.
type BybitMessage struct {
	Topic string `json:"topic"`
	Type  string `json:"type"` // "snapshot" or "delta"
	Ts    int64  `json:"ts"`
	Data  struct {
		Symbol string     `json:"s"`
		Bids   [][]string `json:"b"`
		Asks   [][]string `json:"a"`
		Seq    uint64     `json:"seq"`
	} `json:"data"`
}

// BybitConnector manages the WebSocket connection to Bybit.
type BybitConnector struct {
	url           string
	symbol        string
	book          *lob.OrderBook
	conn          *websocket.Conn
	mu            sync.RWMutex
	lastLatencyMs int64
}

// NewBybitConnector creates a new Bybit WebSocket connector.
func NewBybitConnector(symbol string, book *lob.OrderBook, useTestnet bool) *BybitConnector {
	wsURL := "wss://stream.bybit.com/v5/public/spot"
	baseURL := os.Getenv("BYBIT_BASE_URL")
	if strings.Contains(baseURL, "testnet") {
		wsURL = "wss://stream-testnet.bybit.com/v5/public/spot"
	}
	return &BybitConnector{
		url:    wsURL,
		symbol: symbol,
		book:   book,
	}
}

func (c *BybitConnector) GetLastLatencyMs() int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastLatencyMs
}

// SetSymbol updates the trading symbol, resets the orderbook, and reconnects the WebSocket.
func (c *BybitConnector) SetSymbol(symbol string) {
	c.mu.Lock()
	if c.symbol == symbol {
		c.mu.Unlock()
		return
	}
	log.Printf("🔄 BybitConnector: Switching symbol from %s to %s", c.symbol, symbol)
	c.symbol = symbol
	c.book.Reset(symbol)
	if c.conn != nil {
		c.conn.Close() // Closes current connection, forcing reconnection in Start() loop
	}
	c.mu.Unlock()
}

// Start initiates the WebSocket connection loop with reconnection logic.
func (c *BybitConnector) Start() {
	for {
		c.mu.RLock()
		sym := c.symbol
		c.mu.RUnlock()
		depth := getOrderbookDepth()
		topic := "orderbook." + depth + "." + sym
		log.Printf("Connecting to Bybit WebSocket at %s for %s...", c.url, sym)
		conn, _, err := websocket.DefaultDialer.Dial(c.url, nil)
		if err != nil {
			log.Printf("WebSocket Dial error: %v. Reconnecting in 5s...", err)
			time.Sleep(5 * time.Second)
			continue
		}

		c.mu.Lock()
		c.conn = conn
		c.mu.Unlock()

		// Subscribe to topic
		subReq := map[string]interface{}{
			"op":   "subscribe",
			"args": []string{topic},
		}
		subBytes, _ := json.Marshal(subReq)
		if err := conn.WriteMessage(websocket.TextMessage, subBytes); err != nil {
			log.Printf("Subscription write error: %v", err)
			conn.Close()
			time.Sleep(5 * time.Second)
			continue
		}

		log.Printf("Subscribed successfully to %s", topic)

		// Read message loop
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				log.Printf("WebSocket read error: %v. Reconnecting...", err)
				break
			}

			// Parse message
			var bybitMsg BybitMessage
			if err := json.Unmarshal(msg, &bybitMsg); err != nil {
				continue
			}

			c.mu.RLock()
			currentSym := c.symbol
			c.mu.RUnlock()
			depth := getOrderbookDepth()
			currentTopic := "orderbook." + depth + "." + currentSym

			// Verify it's the subscription topic
			if bybitMsg.Topic != currentTopic {
				continue
			}

			if bybitMsg.Ts > 0 {
				lat := time.Since(time.UnixMilli(bybitMsg.Ts)).Milliseconds()
				c.mu.Lock()
				c.lastLatencyMs = lat
				c.mu.Unlock()
			}

			isSnapshot := bybitMsg.Type == "snapshot"
			c.book.Update(bybitMsg.Data.Bids, bybitMsg.Data.Asks, isSnapshot, bybitMsg.Data.Seq)
		}

		conn.Close()
		time.Sleep(1 * time.Second)
	}
}

package exchange

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// OrderUpdate holds normalized order information passed from WebSocket or simulator.
type OrderUpdate struct {
	OrderId     string
	Symbol      string
	Side        string
	OrderType   string
	Price       float64
	Qty         float64
	Status      string
	CreatedTime int64
}

// PrivateOrderData matches the individual order updates inside Bybit V5 private order messages.
type PrivateOrderData struct {
	Symbol      string `json:"symbol"`
	OrderId     string `json:"orderId"`
	OrderStatus string `json:"orderStatus"`
	Side        string `json:"side"`
	OrderType   string `json:"orderType"`
	Price       string `json:"price"`
	Qty         string `json:"qty"`
	CreatedTime string `json:"createdTime"`
}

// PrivateOrderMessage matches the JSON schema of Bybit V5 private WebSocket order topics.
type PrivateOrderMessage struct {
	Topic string             `json:"topic"`
	Data  []PrivateOrderData `json:"data"`
}

// BybitPrivateWS manages the private execution WS connection for order updates.
type BybitPrivateWS struct {
	apiKey        string
	apiSecret     string
	wsURL         string
	conn          *websocket.Conn
	mu            sync.Mutex
	isStopped     bool
	onOrderUpdate func(uo *OrderUpdate)
}

// NewBybitPrivateWS initializes a private WebSocket client.
func NewBybitPrivateWS(apiKey, apiSecret string, baseURL string, onOrderUpdate func(uo *OrderUpdate)) *BybitPrivateWS {
	// Map REST HTTP base URL to WebSocket base URL
	wsURL := "wss://stream.bybit.com/v5/private"
	if strings.Contains(baseURL, "demo") {
		wsURL = "wss://stream-demo.bybit.com/v5/private"
	} else if strings.Contains(baseURL, "testnet") {
		wsURL = "wss://stream-testnet.bybit.com/v5/private"
	}

	return &BybitPrivateWS{
		apiKey:        apiKey,
		apiSecret:     apiSecret,
		wsURL:         wsURL,
		onOrderUpdate: onOrderUpdate,
	}
}

// Start launches the private WS client connection and message loop.
func (ws *BybitPrivateWS) Start() {
	if ws.apiKey == "" || ws.apiSecret == "" {
		log.Println("[PrivateWS] API Key/Secret missing. Private WebSocket stream disabled.")
		return
	}

	go func() {
		for {
			ws.mu.Lock()
			stopped := ws.isStopped
			ws.mu.Unlock()
			if stopped {
				break
			}

			log.Printf("[PrivateWS] Connecting to private stream at %s...", ws.wsURL)
			err := ws.connectAndAuth()
			if err != nil {
				log.Printf("[PrivateWS] Connection failed: %v. Reconnecting in 5s...", err)
				time.Sleep(5 * time.Second)
				continue
			}

			go ws.pingLoop(ws.conn)
			ws.readLoop()
			log.Println("[PrivateWS] Connection lost. Reconnecting in 5s...")
			time.Sleep(5 * time.Second)
		}
	}()
}

func (ws *BybitPrivateWS) pingLoop(conn *websocket.Conn) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			ws.mu.Lock()
			if ws.conn != conn || ws.isStopped {
				ws.mu.Unlock()
				return
			}
			pingReq := map[string]interface{}{
				"op": "ping",
			}
			pingBytes, _ := json.Marshal(pingReq)
			err := conn.WriteMessage(websocket.TextMessage, pingBytes)
			ws.mu.Unlock()

			if err != nil {
				log.Printf("[PrivateWS] Ping error: %v", err)
				return
			}
		}
	}
}

// Stop terminates the WS connection.
func (ws *BybitPrivateWS) Stop() {
	ws.mu.Lock()
	ws.isStopped = true
	if ws.conn != nil {
		ws.conn.Close()
	}
	ws.mu.Unlock()
}

func (ws *BybitPrivateWS) connectAndAuth() error {
	u, err := url.Parse(ws.wsURL)
	if err != nil {
		return err
	}

	conn, _, err := websocket.DefaultDialer.Dial(u.String(), nil)
	if err != nil {
		return err
	}

	ws.mu.Lock()
	ws.conn = conn
	ws.mu.Unlock()

	// Authenticate
	expires := time.Now().UnixMilli() + 10000
	reqStr := fmt.Sprintf("GET/realtime%d", expires)
	h := hmac.New(sha256.New, []byte(ws.apiSecret))
	h.Write([]byte(reqStr))
	signature := hex.EncodeToString(h.Sum(nil))

	authReq := map[string]interface{}{
		"op":   "auth",
		"args": []interface{}{ws.apiKey, expires, signature},
	}
	authBytes, _ := json.Marshal(authReq)
	if err := conn.WriteMessage(websocket.TextMessage, authBytes); err != nil {
		conn.Close()
		return err
	}

	// Wait for auth confirmation
	_, resp, err := conn.ReadMessage()
	if err != nil {
		conn.Close()
		return err
	}

	var authResp map[string]interface{}
	if err := json.Unmarshal(resp, &authResp); err != nil {
		conn.Close()
		return err
	}

	success, _ := authResp["success"].(bool)
	if !success {
		retMsg, _ := authResp["ret_msg"].(string)
		conn.Close()
		return fmt.Errorf("authentication failed: %s", retMsg)
	}

	log.Println("[PrivateWS] Successfully authenticated with Bybit Private stream.")

	// Subscribe to order topic
	subReq := map[string]interface{}{
		"op":   "subscribe",
		"args": []string{"order"},
	}
	subBytes, _ := json.Marshal(subReq)
	if err := conn.WriteMessage(websocket.TextMessage, subBytes); err != nil {
		conn.Close()
		return err
	}

	log.Println("[PrivateWS] Subscribed successfully to topic: order")
	return nil
}

func (ws *BybitPrivateWS) readLoop() {
	ws.mu.Lock()
	conn := ws.conn
	ws.mu.Unlock()

	if conn == nil {
		return
	}

	defer func() {
		conn.Close()
		ws.mu.Lock()
		if ws.conn == conn {
			ws.conn = nil
		}
		ws.mu.Unlock()
	}()

	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			log.Printf("[PrivateWS] Read error: %v", err)
			break
		}

		// Handle incoming order updates
		var orderMsg PrivateOrderMessage
		if err := json.Unmarshal(msg, &orderMsg); err != nil {
			continue
		}

		if orderMsg.Topic == "order" {
			for _, o := range orderMsg.Data {
				if ws.onOrderUpdate != nil {
					price, _ := strconv.ParseFloat(o.Price, 64)
					qty, _ := strconv.ParseFloat(o.Qty, 64)
					var createdTime int64
					if o.CreatedTime != "" {
						createdTime, _ = strconv.ParseInt(o.CreatedTime, 10, 64)
					}
					if createdTime == 0 {
						createdTime = time.Now().UnixMilli()
					}

					ws.onOrderUpdate(&OrderUpdate{
						OrderId:     o.OrderId,
						Symbol:      o.Symbol,
						Side:        o.Side,
						OrderType:   o.OrderType,
						Price:       price,
						Qty:         qty,
						Status:      o.OrderStatus,
						CreatedTime: createdTime,
					})
				}
			}
		}
	}
}

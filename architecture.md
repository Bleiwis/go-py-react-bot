# Exhaustive Architecture Analysis & Communication Protocol

This document details the target market, component communications, data lifecycle, mathematical calculations, strategy rules, and bracket execution workflows of the trading bot.

---

## 1. Focus Market & Objective

- **Target Market**: **Spot Trading Only** (principally USDT quote pairs, e.g., `MNT/USDT`, `AVNT/USDT`).
- **Strategy Focus**: **High-Frequency Market Making / Liquidity Provision** relying on **PostOnly** limit orders (Maker orders). It exploits short-term imbalances in order books while avoiding taker fees and negative slippage.

---

## 2. Component Diagram & Communication Protocol

```mermaid
graph TD
    %% Component Definitions
    BybitWS[Bybit Public WS & REST APIs]
    BybitPrivate[Bybit Private REST & Private WS]
    GoBackend[Go Backend Orchestrator]
    ReactUI[React Frontend Dashboard]
    PyClient[Python Strategy Client]

    %% Communication Flow
    BybitWS -->|Orderbook Deltas / JSON| GoBackend
    GoBackend -->|Bidirectional gRPC Stream| PyClient
    PyClient -->|Order Placement / gRPC RPC| GoBackend
    GoBackend -->|Telemetry / WebSockets| ReactUI
    ReactUI -->|Manual Control / WebSockets| GoBackend
    GoBackend -->|PostOnly Limit / Market Orders| BybitPrivate
    BybitPrivate -->|Private Fills / Private WS| GoBackend
    GoBackend -->|Initial open orders check / REST| BybitPrivate
```

### Communication Interfaces

1. **Bybit Public WS & REST**: Dynamic JSON streaming of orderbook depth (levels 1 to 200). Historical klines are fetched by the React UI directly via public REST.
2. **Go-Python gRPC (Port 50051)**: High-speed, low-overhead bidirectional stream transmitting structured LOB updates and receiving transaction execution signals.
3. **Go-React WebSocket (Port 8080)**: Telemetry stream for real-time order book plotting, active positions, resource metrics, logs, and active exchange orders.
4. **Bybit Private WS & REST**: Authenticated HMAC-SHA256 connection. Upon startup, Go performs REST queries to initialize open orders. After start, Go streams execution reports (order filled, cancelled, created) in real-time.

---

## 3. Core Mechanics & Technical Code Snippets

### A. Kline Ingestion (REST Ingestion & Tick Aggregation)
Historical candles (klines) are retrieved directly from the public Bybit REST API inside the React frontend in [TradingViewChart.jsx](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/components/TradingViewChart.jsx). 
To prevent execution lag, the frontend requests exactly 300 candles. For sub-minute timeframes (1s, 5s, 15s) not supported by Bybit's public market data endpoint, the chart aggregates raw mid-price ticks in memory. 

For timeframes of 1 minute or longer, the frontend merges the historical REST klines with incoming real-time WebSocket ticks, matching timestamps to avoid duplicate data:

```javascript
// Fetch historical klines directly from Bybit public REST API (CORS-enabled)
useEffect(() => {
  if (!symbol) return;
  const intervalStr = mapTimeframeToBybit(timeframeSec);
  const url = `https://api.bybit.com/v5/market/kline?category=spot&symbol=${symbol}&interval=${intervalStr}&limit=300`;
  
  fetch(url)
    .then((res) => res.json())
    .then((data) => {
      if (data.retCode === 0 && data.result && data.result.list) {
        const list = data.result.list;
        const klines = [];
        // Bybit returns newest first (descending). We want oldest first (ascending).
        for (let i = list.length - 1; i >= 0; i--) {
          const item = list[i];
          klines.push({
            time: Math.floor(Number(item[0]) / 1000), // convert to seconds
            open: Number(item[1]),
            high: Number(item[2]),
            low: Number(item[3]),
            close: Number(item[4]),
          });
        }
        setHistoryKlines(klines);
      }
    })
    .catch((err) => console.error("Failed to fetch historical klines:", err));
}, [symbol, timeframeSec]);

// Merge historical klines and real-time aggregated ticks
const candleData = useMemo(() => {
  if (timeframeSec < 60) {
    // For sub-minute intervals, aggregate ticks directly
    return toCandles(priceSeries, timeframeSec);
  }
  
  const candles = [...historyKlines];
  if (candles.length === 0) {
    return toCandles(priceSeries, timeframeSec);
  }
  
  const liveCandles = toCandles(priceSeries, timeframeSec);
  const lastHistoryTime = candles[candles.length - 1].time;
  
  for (const lc of liveCandles) {
    if (lc.time === lastHistoryTime) {
      candles[candles.length - 1] = lc;
    } else if (lc.time > lastHistoryTime) {
      candles.push(lc);
    }
  }
  
  return candles;
}, [historyKlines, priceSeries, timeframeSec]);
```

---

### B. Orderbook & Ticks Ingestion
Ticks are generated from the public WebSocket orderbook feed (e.g. `orderbook.50.MNTUSDT`) in the Go backend. Bids and asks are streamed at a high refresh rate. The Go backend serializes these depth levels and packs them into the telemetry stream. 

On the frontend, [App.jsx](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/App.jsx) establishes a persistent WebSocket connection to capture telemetry data, and [useBotStore.js](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/store/useBotStore.js) processes the orderbook to calculate the mid-price tick and appends it to the `priceSeries` memory buffer:

```javascript
// App.jsx WebSocket ingestion
useEffect(() => {
  const wsUrl = `ws://${window.location.hostname}:8080/ws`;
  const ws = new WebSocket(wsUrl);

  ws.onopen = () => setWsStatus('CONNECTED');
  ws.onclose = () => setWsStatus('DISCONNECTED');
  ws.onerror = () => setWsStatus('ERROR');

  ws.onmessage = (event) => {
    try {
      const payload = JSON.parse(event.data);
      applyMultiTelemetry(payload);
    } catch (error) {
      addSystemLog(`Failed to parse telemetry payload: ${String(error)}`);
    }
  };

  return () => ws.close();
}, [setWsStatus, applyMultiTelemetry, addSystemLog]);

// useBotStore.js state processing
const bids = Array.isArray(botData.bids) ? botData.bids : existing.bids;
const asks = Array.isArray(botData.asks) ? botData.asks : existing.asks;
const bestBid = bids[0]?.[0] || 0;
const bestAsk = asks[0]?.[0] || 0;
const midPrice = bestBid && bestAsk ? (bestBid + bestAsk) / 2 : 0;
const eventTimeSec = Math.floor(Date.now() / 1000);

let priceSeries = [...existing.priceSeries];
if (midPrice > 0) {
  priceSeries.push({ time: eventTimeSec, value: midPrice });
  // Prevent memory leaks
  if (priceSeries.length > 2500) {
    priceSeries = priceSeries.slice(priceSeries.length - 2500);
  }
}
```

---

### C. Buy & Sell Executions (Maker Protection & Native Stop Loss)
Order placement is processed in Go by [client.go](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/exchange/client.go).
To avoid high Taker fees and ensure orders execute strictly as Maker orders, the backend runs limit orders through `enforceMakerFilter`. If a buy price crosses the spread (i.e. is greater than or equal to the best ask) or a sell price crosses the spread (i.e. is less than or equal to the best bid), the price is adjusted to rest on the spread boundary.

Additionally, in **Live Trading Mode**, rather than relying solely on local Stop Losses, the bot attaches a **Native Stop Loss (SL)** parameter during order placement to minimize risk in high-volatility situations:

```go
// client.go PlaceOrderWithStopLoss implementation
func (c *BybitClient) PlaceOrderWithStopLoss(side string, symbol string, price float64, qty float64, orderType string, stopLoss float64) (string, float64, float64, error) {
	if c.isStopped {
		return "", 0.0, 0.0, fmt.Errorf("order execution blocked: bot is stopped (Emergency Stop Active)")
	}

	qtyPrecision, pricePrecision := c.GetSymbolPrecisions(symbol)
	adjustedPrice := price
    
    // ... Enforce Maker Filter and override size based on USDT capital
    
	orderId := fmt.Sprintf("ord_%d", time.Now().UnixNano())

	if c.isSimulated {
		log.Printf("[SIMULATOR] Placed %s %s %s order @ %s (Qty: %s) with StopLoss: %.6f [ID: %s]",
			orderType, side, symbol, strconv.FormatFloat(adjustedPrice, 'f', pricePrecision, 64), strconv.FormatFloat(qty, 'f', qtyPrecision, 64), stopLoss, orderId)
		
        // Trigger simulated order update callback
		c.mu.RLock()
		cb := c.OnOrderUpdate
		c.mu.RUnlock()
		if cb != nil {
			cb(&OrderUpdate{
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

	// Live API Order with Native Stop Loss
	endpoint := "/v5/order/create"
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	recvWindow := "5000"

	reqBody := map[string]interface{}{
		"category":    "spot",
		"symbol":      symbol,
		"side":        side,
		"orderType":   "Limit",
		"qty":         strconv.FormatFloat(qty, 'f', qtyPrecision, 64),
		"price":       strconv.FormatFloat(adjustedPrice, 'f', pricePrecision, 64),
		"timeInForce": "PostOnly",
		"tpslMode":    "Full",
		"stopLoss":    strconv.FormatFloat(stopLoss, 'f', pricePrecision, 64),
	}
    // ... (HMAC Signature and Request dispatch)
}
```

---

### D. Trailing Stop & Bracket Calculations
The state machine managing open positions and their exits resides in [trailing.go](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/execution/trailing.go).

1. **Take Profit (TP)**: When an entry limit order is filled, the `TrailingManager` calculates a TP target and places a resting **Limit Order** on Bybit at:
   - **Long**: $\text{EntryPrice} \times (1.0 + \frac{\text{tpPct}}{100})$
   - **Short**: $\text{EntryPrice} \times (1.0 - \frac{\text{tpPct}}{100})$
2. **Stop Loss (SL)**: In Live Mode, the TP limit order has a native SL attached. In simulated/dry-run mode, the Stop Loss is tracked in-memory.
3. **FSM Execution Loop**: Go runs a goroutine checking the live best bid (for Longs) and best ask (for Shorts) against the SL boundary every **200ms**. If crossed, Go cancels the resting TP order and exits the position with a market execution order:

```go
// Check and execute Stop Loss in trailing.go runLoop()
if !tm.client.IsSimulated() && trail.TPOrderId != "" && trail.TPOrderId != "replacing..." {
	go func(sym string, oldId string, qty float64) {
		_ = tm.client.CancelOrder(sym, oldId)
		_, _ = tm.client.PlaceEmergencyStopMarket(sym, "SELL", qty)
	}(trail.Symbol, trail.TPOrderId, trail.Qty)
}

if tm.client.IsSimulated() && trail.TPOrderId != "" {
	if ord, exists := tm.activeOrders[trail.TPOrderId]; exists {
		ord.Status = "Filled"
	}
}

delete(tm.activeTrails, parentId)
if tm.OnStateChange != nil {
	go tm.OnStateChange()
}
```

---

### E. Real-time Bybit Active Orders Tracking & Startup Sync
Rather than polling the Bybit API periodically (which risks rate-limiting under a high-frequency layout), the bot queries the current state once at startup, and then maintains the list of active orders in real-time through the private WebSocket `"order"` stream.

#### 1. REST Open Orders Startup Synchronization
When the bot is started or configured, `TrailingManager` performs an initial query of active orders on Spot and populates them into memory:

```go
// trailing.go Start() initialization
go func() {
	orders, err := tm.client.GetOpenOrders(tm.book.Symbol)
	if err != nil {
		log.Printf("[STATE MACHINE] Error initializing open orders for %s: %v", tm.book.Symbol, err)
		return
	}
	if len(orders) > 0 {
		tm.mu.Lock()
		for _, o := range orders {
			tm.activeOrders[o.OrderId] = &OpenOrder{
				ID:        o.OrderId,
				Symbol:    o.Symbol,
				Side:      o.Side,
				OrderType: o.OrderType,
				Qty:       o.Qty,
				Price:     o.Price,
				Status:    o.Status,
				CreatedAt: o.CreatedTime,
			}
		}
		tm.mu.Unlock()
		if tm.OnStateChange != nil {
			tm.OnStateChange()
		}
	}
}()
```

#### 2. Private WebSocket Stream Updates
All real-time execution reports (created, partially filled, filled, cancelled, rejected) received on the private WS connection are routed to the TrailingManager:

```go
// private_ws.go parsing and routing loop
if orderMsg.Topic == "order" {
	for _, o := range orderMsg.Data {
		if ws.onOrderUpdate != nil {
			price, _ := strconv.ParseFloat(o.Price, 64)
			qty, _ := strconv.ParseFloat(o.Qty, 64)
			var createdTime int64
			if o.CreatedTime != "" {
				createdTime, _ = strconv.ParseInt(o.CreatedTime, 10, 64)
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
```

```go
// trailing.go order state tracking
func (tm *TrailingManager) ProcessOrderUpdate(uo *exchange.OrderUpdate) {
	tm.mu.Lock()
	ord, exists := tm.activeOrders[uo.OrderId]
	if !exists {
		ord = &OpenOrder{
			ID:        uo.OrderId,
			Symbol:    uo.Symbol,
			Side:      uo.Side,
			OrderType: uo.OrderType,
			Qty:       uo.Qty,
			Price:     uo.Price,
			CreatedAt: uo.CreatedTime,
		}
		tm.activeOrders[uo.OrderId] = ord
	}
	ord.Status = uo.Status

	// Prune old closed orders if size > 50 to maintain memory profile
	if len(tm.activeOrders) > 50 {
		var oldestKey string
		var oldestTime int64 = 9223372036854775807
		for k, o := range tm.activeOrders {
			if o.Status == "Filled" || o.Status == "Cancelled" || o.Status == "Rejected" {
				if o.CreatedAt < oldestTime {
					oldestTime = o.CreatedAt
					oldestKey = k
				}
			}
		}
		if oldestKey != "" {
			delete(tm.activeOrders, oldestKey)
		}
	}
	tm.mu.Unlock()

	tm.UpdateTrailStatus(uo.OrderId, uo.Status)
}
```

---

### F. Python Strategy Client FSM State Synchronization
To prevent the Python strategy FSM from getting stuck or placing redundant entry limit orders, its local state is synchronized with the Go execution manager's fill reports over the gRPC stream. When the Python client processes an execution fill, it immediately updates and persists its FSM state:

```python
# strategy-python/grpc/client.py FSM state synchronization
for event in response_stream:
    if event.HasField("fill"):
        fill = event.fill
        print(f"[gRPC] Execution Fill Event: {fill.symbol} {fill.side} {fill.quantity} @ {fill.price}")
        
        # Synchronize local state variables based on gRPC execution reports
        if fill.side.upper() == "BUY":
            self.in_position = True
            self.active_position_side = "BUY"
            self.active_position_qty = fill.quantity
        elif fill.side.upper() == "SELL":
            self.in_position = False
            self.active_position_side = None
            self.active_position_qty = 0.0
            
        self.save_state()
```

---

### G. Technical Analysis Indicators & Recommendation Engine (26 Indicators)
Technical recommendations are computed locally inside the user's browser within [TradingViewChart.jsx](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/components/TradingViewChart.jsx). The client uses the historical and live-merged candle data to calculate a total of **26 technical analysis indicators** (EMA, SMA, RSI, MACD, Stochastic, CCI, ADX, Momentum, Ichimoku, Bollinger Bands, and Pivot points).

These indicators are parsed to return Sell, Neutral, and Buy recommendation scores, which are rendered using three SVG gauges (Oscillators, Moving Averages, and a Summary consensus panel):

```javascript
// Local Technical Analysis Indicators in TradingViewChart.jsx
const indicators = useMemo(() => {
  if (candleData.length < 20) {
    return {
      oscillators: { buy: 0, sell: 0, neutral: 1 },
      movingAverages: { buy: 0, sell: 0, neutral: 1 },
      summary: { buy: 0, sell: 0, neutral: 2 }
    };
  }

  const closes = candleData.map(c => c.close);
  const latestClose = closes[closes.length - 1];

  // Moving Averages calculations
  const ema9 = calculateEMA(closes, 9);
  const ema21 = calculateEMA(closes, 21);
  const ema50 = calculateEMA(closes, 50);
  const sma50 = calculateSMA(closes, 50);
  const sma200 = calculateSMA(closes, 200);

  let maBuy = 0;
  let maSell = 0;
  let maNeutral = 0;

  // EMA Cross (9 over 21)
  if (ema9[ema9.length - 1] > ema21[ema21.length - 1]) maBuy++;
  else maSell++;

  // Price relative to SMA50
  const latestSma50 = sma50[sma50.length - 1];
  if (!isNaN(latestSma50)) {
    if (latestClose > latestSma50) maBuy++;
    else maSell++;
  } else {
    maNeutral++;
  }
  // ... (Full calculations for all 26 indicators, including RSI, MACD, Stochastics, etc.)
  
  return {
    oscillators: { buy: oscBuy, sell: oscSell, neutral: oscNeutral },
    movingAverages: { buy: maBuy, sell: maSell, neutral: maNeutral },
    summary: {
      buy: oscBuy + maBuy,
      sell: oscSell + maSell,
      neutral: oscNeutral + maNeutral
    }
  };
}, [candleData]);
```

---

## 4. Live Telemetry Pipeline (Go to React)

### A. Transmission Mechanics
The Go backend launches a dedicated background channel in [main.go](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/main.go) to package telemetry and broadcast it to the UI.

- **Transport**: Gorilla WebSockets.
- **Interval**: **100ms** (10 Hz push frequency).
- **Metric Ingestion**: Aggregates CPU and RAM stats from Go and Python processes every 10 ticks (once per second).

```go
// Telemetry loop inside main.go
go func() {
    ticker := time.NewTicker(100 * time.Millisecond) // 10 Hz telemetry rate
    goPid := os.Getpid()
    var goCpu, goMem, pyCpu, pyMem float64
    var tickCount int

    for range ticker.C {
        tickCount++
        if tickCount%10 == 0 { // Resource metrics once per second
            goCpu, goMem = getProcessResourceUsage(goPid)
            pyCpu, pyMem = getAggregatePythonResourceUsage()
        }

        // Collect all bots' state profiles
        botTelemetry := botMgr.GetAllTelemetry()

        logMu.Lock()
        logsCopy := make([]string, len(logBuffer))
        copy(logsCopy, logBuffer)
        logMu.Unlock()

        // Get connector network latencies
        var bybitLat int64
        for _, sym := range botMgr.GetSymbols() {
            bot := botMgr.GetBot(sym)
            if bot != nil && bot.Connector != nil {
                lat := bot.Connector.GetLastLatencyMs()
                if lat > bybitLat {
                    bybitLat = lat
                }
            }
        }

        var grpcLat int64
        if serverImpl != nil {
            grpcLat = serverImpl.GetLastGrpcLatencyMs()
        }

        payload := &web.MultiTelemetryPayload{
            Bots:           botTelemetry,
            Logs:           logsCopy,
            BybitLatencyMs: bybitLat,
            GrpcLatencyMs:  grpcLat,
            GoCpu:          goCpu,
            GoMem:          goMem,
            PyCpu:          pyCpu,
            PyMem:          pyMem,
        }

        // Broadcast to React clients
        hub.BroadcastMulti(payload)
    }
}()
```

---

## 5. UI Elements & User Operations

### A. Rendered UI Layout
The React frontend dashboard renders:
1. **Header Panel**: Displays API latencies (Bybit, gRPC), process CPU/memory usage, connection indicators, and global simulation state toggles.
2. **Sidebar**: Lists configured bots with status badges (Active/Paused/Error), realized/unrealized P&L tracker, and quick delete/toggle actions.
3. **Recommendation Gauges**: Displays the three SVG gauges representing Oscillator, Moving Average, and Summary consensus zones (based on 26 computed indicators).
4. **TradingView Candlestick Chart**: Renders 300 klines with an auto-zoom lock showing the last 40 candles. Renders horizontal lines for Support Wall, Resistance Wall, Position entry price, and resting Take Profit levels.
5. **Orderbook Depth Profile**: Displays bid/ask queues directly from the exchange.
6. **Order Requests Panel**: Displays active and recently-closed exchange orders in real-time, showing Time, Symbol, Side, Type, Quantity, Price, and Status.
7. **Transaction Logs**: Real-time audit trail displaying order fill events, state machine updates, and API errors.

### B. User Actions on Frontend
Using the REST and WebSocket endpoints exposed by the Go backend, users can:
- **Add Bots**: Instantiate a new bot by defining the symbol and initial strategy.
- **Delete Bots**: Permanently remove bot profiles (this updates the Go backend's state persistence layer in `backend-state.json`).
- **Toggle Bot Status**: Play or pause bot execution instantly.
- **Adjust Configuration**: Edit variables on-the-fly, including:
  - **Capital size (USDT)**
  - **Entry Price offset**
  - **Stop Loss / Take Profit percentages**
  - **Indicator thresholds (Wall sensitivity, Standard Deviation rules)**
- **Chart Interactions**: Select timeframes (from 1s to 1D) and zoom or pan.

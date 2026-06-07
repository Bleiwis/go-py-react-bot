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
    PyClient[Python Strategy Client ×N]
    BotMgr[BotManager - Multi-Symbol Orchestrator]
    TestHarness[Test Harness / Backtester]
    MockExchange[Mock Exchange Server]

    %% Communication Flow
    BybitWS -->|Orderbook Snapshots+Deltas / JSON WS| GoBackend
    GoBackend -->|Bidirectional gRPC Stream 200Hz| PyClient
    PyClient -->|Trade Signals / gRPC Unary RPC| GoBackend
    GoBackend -->|Telemetry / WebSockets 10Hz| ReactUI
    ReactUI -->|REST API / WebSockets| GoBackend
    GoBackend -->|PostOnly Limit / Market Orders| BybitPrivate
    BybitPrivate -->|Private Fills / Private WS| GoBackend
    GoBackend -->|Initial open orders check / REST| BybitPrivate
    GoBackend --- BotMgr
    BotMgr -->|Spawns per-symbol| PyClient
    TestHarness -.->|Historical Replay gRPC| PyClient
    MockExchange -.->|PostOnly Validation| GoBackend
```

### Communication Interfaces

1. **Bybit Public WS & REST**: Dynamic JSON streaming of orderbook depth (levels 1 to 200, configurable via `ORDERBOOK_DEPTH` env var). Historical klines are fetched by the React UI directly via public REST. The connector (`BybitConnector`) manages auto-reconnection with a 5s backoff.
2. **Go-Python Hybrid IPC (Port 50051 & Shared Memory)**: High-speed, ultra-low-latency data transfer. Go streams lightweight `MarketEvent` tick messages (containing empty `Bids` and `Asks`) over gRPC to Python to notify of new ticks. Upon receiving the tick, Python accesses the full, heavy Limit Order Book snapshots (up to 200 depth) directly from a memory-mapped file (`ob_shm_<SYMBOL>.dat`) using `np.frombuffer` views (zero-copy). Unary gRPC RPCs are still used for trade execution signals. Protocol defined in [`trading.proto`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/proto/trading.proto).
3. **Go-React WebSocket (Port 8080)**: Telemetry stream at **10 Hz** (100ms ticker) for real-time order book plotting, active positions, resource metrics, logs, active exchange orders, wall detection levels, and fill events.
4. **Go-React REST API (Port 8080)**: Full CRUD endpoints for bot management, global config, manual orders, balance queries, symbols list, and backtest summaries.
5. **Bybit Private WS & REST**: Authenticated HMAC-SHA256 connection. Upon startup, Go performs REST queries to initialize open orders. After start, Go streams execution reports (order filled, cancelled, created) in real-time via `wss://stream-testnet.bybit.com/v5/private` (or mainnet equivalent). Reconnects automatically with 5s backoff.

---

## 3. Multi-Bot Orchestration Layer

### A. BotManager Architecture

The system supports **multiple simultaneous trading bots** (one per symbol), orchestrated by [`BotManager`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/botmanager/bot_manager.go). Each bot is a `BotInstance` containing:

- **`OrderBook`** (`lob.OrderBook`): In-memory Limit Order Book maintained from Bybit WS
- **`BybitConnector`**: Per-symbol public WebSocket connection to Bybit
- **`TrailingManager`**: State machine managing trailing TP/SL and order tracking
- **`BotConfig`**: Per-bot configurable parameters (capital, wall sensitivity, std threshold, risk threshold, isActive)
- **`exec.Cmd`**: Handle to the spawned Python strategy client process

```go
// BotInstance represents a single symbol's trading pipeline.
type BotInstance struct {
	Symbol      string
	Book        *lob.OrderBook
	Connector   *exchange.BybitConnector
	TrailingMgr *execution.TrailingManager
	Config      BotConfig
	Cmd         *exec.Cmd
	Shm         *lob.ShmWriter
	mu          sync.RWMutex
}
```

### B. Per-Bot Python Process Spawning

When a bot is added via `BotManager.AddBot()`, Go spawns a **dedicated Python strategy client** as a child process. The symbol is injected via environment variable:

```go
cmd := exec.Command("../venv/bin/python3", "../strategy-python/grpc/client.py")
cmd.Env = append(os.Environ(),
    "PYTHONUNBUFFERED=1",
    "SYMBOL="+symbol,
)
```

Each Python client writes to its own log file (`python_<SYMBOL>.log`) and maintains its own FSM state file (`python-state-<SYMBOL>.json`). On bot removal, the Python process is killed via `Process.Kill()`.

### C. Default Bot Configuration

New bots start in **monitoring-only** mode (`IsActive: false`) with sensible defaults defined in [`bot_config.go`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/botmanager/bot_config.go):

```go
func DefaultBotConfig() BotConfig {
    return BotConfig{
        Capital:         100.0,     // USDT
        WallSensitivity: 0.20,      // 20% vacuum threshold
        StdThreshold:    2.5,       // σ multiplier for wall detection
        RiskThreshold:   2.5,
        IsActive:        false,
    }
}
```

---

## 4. Core Mechanics & Technical Code Snippets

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
Ticks are generated from the public WebSocket orderbook feed (e.g. `orderbook.50.MNTUSDT`) in the Go backend. The [`BybitConnector`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/exchange/bybit.go) subscribes to Bybit's V5 public WS and feeds snapshots/deltas into the in-memory [`OrderBook`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/lob/book.go). The book uses a `map[float64]float64` for both bids and asks, with zero-quantity levels pruned on delta:

```go
// book.go Update applies orderbook snapshot/delta price levels.
func (ob *OrderBook) Update(bids [][]string, asks [][]string, isSnapshot bool) {
    ob.mu.Lock()
    defer ob.mu.Unlock()
    if isSnapshot {
        clear(ob.bids)
        clear(ob.asks)
    }
    for _, bid := range bids {
        price, _ := strconv.ParseFloat(bid[0], 64)
        qty, _ := strconv.ParseFloat(bid[1], 64)
        if qty == 0.0 {
            delete(ob.bids, price)
        } else {
            ob.bids[price] = qty
        }
    }
    // ... same for asks
}
```

The connector also measures **exchange latency** on every message by comparing the Bybit-provided `ts` field against local time, exposed via `GetLastLatencyMs()`.

On the frontend, [App.jsx](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/App.jsx) establishes a persistent WebSocket connection to capture telemetry data, and [useBotStore.js](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/store/useBotStore.js) processes the orderbook to calculate the mid-price tick and appends it to the `priceSeries` memory buffer (capped at 2500 ticks):

```javascript
// useBotStore.js — mid-price tick generation and buffer management
const bids = Array.isArray(botData.bids) ? botData.bids : existing.bids;
const asks = Array.isArray(botData.asks) ? botData.asks : existing.asks;
const bestBid = bids[0]?.[0] || 0;
const bestAsk = asks[0]?.[0] || 0;
const midPrice = bestBid && bestAsk ? (bestBid + bestAsk) / 2 : 0;
const eventTimeSec = Math.floor(Date.now() / 1000);

let priceSeries = [...existing.priceSeries];
if (midPrice > 0) {
  // Deduplicate same-second ticks by overwriting
  if (priceSeries.length > 0 && priceSeries[priceSeries.length - 1].time === eventTimeSec) {
    priceSeries[priceSeries.length - 1] = { time: eventTimeSec, value: midPrice };
  } else {
    priceSeries.push({ time: eventTimeSec, value: midPrice });
  }
  if (priceSeries.length > 2500) {
    priceSeries = priceSeries.slice(priceSeries.length - 2500);
  }
}
```

---

### C. Buy & Sell Executions (Maker Protection & Native Stop Loss)
Order placement is processed in Go by [client.go](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/exchange/client.go).
To avoid high Taker fees and ensure orders execute strictly as Maker orders, the backend runs limit orders through `enforceMakerFilter`. If a buy price crosses the spread (i.e. is greater than or equal to the best ask) or a sell price crosses the spread (i.e. is less than or equal to the best bid), the price is adjusted to rest on the spread boundary.

#### Dynamic Quantity Override
Before placing any order, the client dynamically overrides the order quantity based on the configured **USDT capital target**, dividing capital by adjusted price and enforcing symbol-specific precision:

```go
if capUSDT > 0 && adjustedPrice > 0 {
    qty = capUSDT / adjustedPrice
    qtyStr := strconv.FormatFloat(qty, 'f', qtyPrecision, 64)
    qty, _ = strconv.ParseFloat(qtyStr, 64)
}
```

#### Dynamic Symbol Precision Resolution
On bot creation, [`FetchSymbolPrecision`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/exchange/client.go#L174-L232) queries the Bybit REST API (`/v5/market/instruments-info`) to dynamically resolve `basePrecision` (qty) and `tickSize` (price) for each symbol. In simulation mode, it always queries the **live Bybit mainnet** to ensure correct precisions:

```go
if c.isSimulated || strings.Contains(c.baseURL, "testnet") {
    url = "https://api.bybit.com/v5/market/instruments-info?category=spot&symbol=" + symbol
}
```

#### Native Stop Loss in Live Mode
In **Live Trading Mode**, rather than relying solely on local Stop Losses, the bot attaches a **Native Stop Loss (SL)** parameter during TP order placement via `PlaceOrderWithStopLoss`:

```go
if stopLoss > 0 {
    reqBody["stopLoss"] = strconv.FormatFloat(stopLoss, 'f', pricePrecision, 64)
    reqBody["slOrderType"] = "Market"
    reqBody["slTriggerBy"] = "LastPrice"
}
```

---

### D. Trailing Stop & Bracket Calculations
The state machine managing open positions and their exits resides in [trailing.go](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/execution/trailing.go).

#### Environment-Configurable Parameters
All trailing parameters are sourced from environment variables with sensible defaults:

| Variable | Default | Description |
|---|---|---|
| `TRAILING_TP_PCT` | 0.80% | Take Profit distance from entry |
| `TRAILING_SL_PCT` | 0.80% | Stop Loss distance from entry |
| `TRAILING_OFFSET_PCT` | 0.50% | Trailing offset for price tracking |
| `TRAILING_MAKER_FEE_PCT` | 0.10% | Assumed maker fee for profit calc |
| `TRAILING_TAKER_FEE_PCT` | 0.10% | Assumed taker fee for profit calc |
| `TRAILING_MIN_NET_PROFIT_PCT` | 0.05% | Minimum net profit threshold |
| `TRAILING_RETRACE_CONFIRM_TICKS` | 2 | Ticks to confirm retrace |

#### Take Profit / Stop Loss Lifecycle

1. **Take Profit (TP)**: When an entry limit order is filled, the `TrailingManager` calculates a TP target and places a resting **Limit Order** on Bybit at:
   - **Long**: $\text{EntryPrice} \times (1.0 + \frac{\text{tpPct}}{100})$
   - **Short**: $\text{EntryPrice} \times (1.0 - \frac{\text{tpPct}}{100})$
2. **Stop Loss (SL)**: In Live Mode, the TP limit order has a native SL attached (`PlaceOrderWithStopLoss`). In simulated/dry-run mode, the Stop Loss is tracked in-memory.
3. **Trailing Cancel/Replace**: When the market moves in favor (PeakPrice increases for Longs), the system issues a **Cancel/Replace** on the resting TP order to trail the price higher. To avoid rate-limiting, replacement only triggers when the new TP exceeds the current TP by at least `0.5 * offset`:

```go
if !tm.client.IsSimulated() && trail.TPOrderId != "" && trail.TPOrderId != "replacing..." && newTP > trail.TPPrice + (trail.Offset * 0.5) {
    oldOrderId := trail.TPOrderId
    trail.TPOrderId = "replacing..."
    go func(t *TrailState, oldId string, nTP float64, nSL float64, pId string) {
        _ = tm.client.CancelOrder(t.Symbol, oldId)
        newId, placedP, _, err := tm.client.PlaceOrderWithStopLoss("SELL", t.Symbol, nTP, t.Qty, "Limit", nSL)
        
        tm.mu.Lock()
        defer tm.mu.Unlock()
        if currentTrail, exists := tm.activeTrails[pId]; exists {
            if err == nil {
                currentTrail.TPOrderId = newId
                currentTrail.TPPrice = placedP
            } else {
                currentTrail.TPOrderId = oldId // restore
            }
        } else {
            // Trail was deleted (emergency exit occurred). Clean up the orphaned newly created order.
            if err == nil {
                go tm.client.CancelOrder(t.Symbol, newId)
            }
        }
    }(trail, oldOrderId, newTP, newSL, parentId)
}
```

4. **FSM Execution Loop**: Go runs a goroutine checking the live best bid (for Longs) and best ask (for Shorts) against both a trailing SL (`PeakPrice - offset`) and a hard SL (`EntryPrice * (1 - slPct/100)`) every **200ms**. If either is crossed, Go cancels the resting TP order and exits with a market order. To avoid race conditions while replacing orders, the emergency exit order is always executed, and any new/orphaned replacement orders are cleaned up dynamically:

```go
trailingSL := trail.PeakPrice - trail.Offset
hardSL := trail.EntryPrice * (1.0 - tm.slPct/100.0)
if midPrice <= trailingSL || midPrice <= hardSL {
    // Cancel resting TP and emergency market exit
    if !tm.client.IsSimulated() {
        go func(sym string, oldId string, qty float64) {
            if oldId != "" && oldId != "replacing..." {
                _ = tm.client.CancelOrder(sym, oldId)
            }
            _, _ = tm.client.PlaceEmergencyStopMarket(sym, "SELL", qty)
        }(trail.Symbol, trail.TPOrderId, trail.Qty)
    }
    delete(tm.activeTrails, parentId)
}
```

---

### E. Real-time Bybit Active Orders Tracking & Startup Sync
Rather than polling the Bybit API periodically (which risks rate-limiting under a high-frequency layout), the bot queries the current state once at startup, and then maintains the list of active orders in real-time through the private WebSocket `"order"` stream.

#### 1. REST Open Orders Startup Synchronization
When the bot is started or configured, `TrailingManager` performs an initial query of active orders on Spot and populates them into memory:

```go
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
                ID: o.OrderId, Symbol: o.Symbol, Side: o.Side,
                OrderType: o.OrderType, Qty: o.Qty, Price: o.Price,
                Status: o.Status, CreatedAt: o.CreatedTime,
            }
        }
        tm.mu.Unlock()
    }
}()
```

#### 2. Private WebSocket Stream Updates
All real-time execution reports (created, partially filled, filled, cancelled, rejected) received on the private WS connection are routed through [`BybitPrivateWS`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/exchange/private_ws.go) to the TrailingManager:

```go
// private_ws.go — Auth uses HMAC-SHA256 of "GET/realtime{expires}"
expires := time.Now().UnixMilli() + 10000
reqStr := fmt.Sprintf("GET/realtime%d", expires)
h := hmac.New(sha256.New, []byte(ws.apiSecret))
h.Write([]byte(reqStr))
signature := hex.EncodeToString(h.Sum(nil))

// Subscribes to topic: "order"
// On each message, routes to OnOrderUpdate callback → TrailingManager.ProcessOrderUpdate
```

The private WS client has a **persistent reconnection loop** — if connection drops, it waits 5 seconds then retries indefinitely. When switching from Live to Simulation mode, the private WS is cleanly shut down; when switching back, it is re-established.

#### 3. Order Pruning
To maintain a bounded memory profile, the `ProcessOrderUpdate` function prunes the oldest closed orders when the map exceeds 50 entries.

---

### F. Python Strategy Client — Signal Engine

The Python strategy client ([`client.py`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/strategy-python/grpc/client.py)) implements a sophisticated signal engine with multiple risk layers:

#### 1. Hybrid Shared Memory + gRPC Stream
The client maps the symbol's `ob_shm_<SYMBOL>.dat` file at startup using Python's native `mmap` module, and connects to the gRPC bidirectional stream `StreamMarketData`. When Go sends a lightweight tick event over gRPC, the Python client wakes up and uses `np.frombuffer` to instantly parse the raw price/quantity arrays from the memory-mapped file with zero-copy. This eliminates HTTP/2 and Protobuf decoding overhead:

```python
# Reconstruct arrays directly from mapped memory offsets
level_dtype = np.dtype([('price', 'f8'), ('quantity', 'f8')])
bids_count = np.frombuffer(shm_mem, dtype=np.int32, count=1, offset=16)[0]
bids_data = np.frombuffer(shm_mem, dtype=level_dtype, count=int(bids_count), offset=24)
bids_prices = bids_data['price'].copy()
bids_qtys = bids_data['quantity'].copy()
```

#### 2. Numba JIT-Accelerated Analysis
Mathematical indicators in [`math_utils.py`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/strategy-python/grpc/math_utils.py) use **Numba `@njit(cache=True)`** for near-C performance:

| Function | Description |
|---|---|
| `calculate_weighted_obi()` | Weighted Order Book Imbalance — levels closer to mid get higher weight (1/distance) |
| `detect_walls()` | Volume spike detection: levels exceeding `mean + std_threshold × σ` |
| `calculate_wall_mid()` | Asymmetric mid-price biased towards the largest buy/sell wall |
| `calculate_ofi()` | Level 1 Order Flow Imbalance between consecutive bid/ask states |

#### 3. Wall Maturity Filter (Anti-Spoofing)
Detected walls are tracked with timestamps in `buy_walls_history` / `sell_walls_history` dictionaries. A wall must persist for **≥ 2.0 seconds** before qualifying as a valid signal anchor, filtering out short-lived spoofing:

```python
wall_age = now - self.buy_walls_history.get(highest_buy_wall, now)
if wall_age >= 2.0:
    # Wall has matured — proceed with signal
```

#### 4. Order Layering
When trade notional value exceeds **$15 USDT**, the client places **3 layered orders** to improve fill probability:

| Layer | Price | Quantity Share |
|---|---|---|
| Aggressive | `wall_price + entry_offset` | 40% |
| Mid | `wall_price + entry_offset - entry_offset` | 35% |
| Defensive | `wall_price` (at the wall) | 25% |

For smaller trades, a single order is placed at the aggressive entry price. Each layer is dispatched in a separate daemon thread for non-blocking execution.

#### 5. Signal Generation Conditions

- **Buy Signal**: `OBI > 0.35` AND mature buy wall present AND `entry_price < best_ask` AND cooldown > 5s
- **Sell Signal**: `OBI < -0.35` AND mature sell wall present AND `entry_price > best_bid` AND cooldown > 5s

#### 6. Order Book Vacuum Detection (Kill-Switch)
While in a position, the client continuously monitors the **protecting wall** (the wall that justified the entry). If the wall's quantity drops below `wall_sensitivity × initial_qty` (default 20% of original), the client triggers an **emergency KILL_SWITCH** signal:

```python
if wall_qty < self.wall_sensitivity * self.protecting_wall_initial_qty:
    self.send_trade_signal("KILL_SWITCH", symbol, 0.0, self.active_position_qty)
```

#### 7. Drawdown Manager
After emergency exits, the client adjusts future trade sizing using a **20-period SMA of equity**. If equity falls below 95% of its SMA(20), order quantity is halved:

```python
if self.equity < 0.95 * sma_20:
    return self.base_trade_qty * 0.5
```

#### 8. FSM State Persistence
The Python client persists its finite state machine to `python-state-<SYMBOL>.json` on every state transition (entry, exit, fill). This file is loaded on restart to prevent duplicate entries or stuck states:

```python
state = {
    "last_signal_time": self.last_signal_time,
    "in_position": self.in_position,
    "protecting_wall_price": self.protecting_wall_price,
    "protecting_wall_initial_qty": self.protecting_wall_initial_qty,
    "active_position_side": self.active_position_side,
    "active_position_qty": self.active_position_qty,
}
```

#### 9. gRPC Fill Event Synchronization
When the Python client receives a `FillEvent` via the bidi stream, it synchronizes its local state to prevent redundant entries:

```python
for event in stream:
    if event.HasField("fill"):
        fill = event.fill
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

#### 10. Dynamic Configuration Hot-Reload
The Go gRPC server pushes `ConfigEvent` messages through the stream when the user changes `wallSensitivity` or `stdThreshold` from the UI. The Python client updates its parameters in real-time without restarting:

```python
elif event.HasField("config"):
    config = event.config
    self.wall_sensitivity = config.wall_sensitivity
    self.std_threshold = config.std_threshold
```

#### 11. Orphan Process Detection
Each Python client monitors its parent PID. If adopted by PID 1 (init), it exits gracefully:

```python
if os.getppid() == 1:
    logger.warning("Parent process died. Exiting strategy client.")
    self.running = False
    break
```

#### 12. Exponential Backoff Reconnection
On gRPC stream disconnection, the client reconnects with **exponential backoff** (0.5s → 60s max, with jitter):

```python
backoff = min(max_backoff, backoff * 2.0) + random.uniform(0, 0.5)
```

---

### G. Asynchronous Technical Analysis Recommendation Engine (26 Indicators)
Technical recommendations are computed in the user's browser, offloaded from React's main thread to a dedicated background **Web Worker** ([`ta.worker.js`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/workers/ta.worker.js)). This prevents blocking the browser's Event Loop at high tick rates (10 Hz).

Every time the chart component receives new candle data, it posts the data to the worker. The worker computes the consensus scores of **26 indicators** (EMA, SMA, RSI, MACD, Stochastic, CCI, ADX, Momentum, Ichimoku, VWMA, etc.) and posts the summary back to React state:

```javascript
// Post updates to Web Worker
useEffect(() => {
  if (workerRef.current && candleData.length > 0) {
    workerRef.current.postMessage({ candleData });
  }
}, [candleData]);

// Worker handles messages and computes recommendation scores asynchronously
self.onmessage = (e) => {
  const { candleData } = e.data;
  // ... (Calculates 26 indicator scores)
  self.postMessage({ oscillators, movingAverages, summary });
};
```

---

## 5. Persistence & State Management

### A. Backend State Persistence
The Go backend persists multi-bot state to [`backend-state.json`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/backend-state.json) via [`persistence.go`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/execution/persistence.go). The state is saved on every configuration change, trail state change, or bot add/remove:

```go
type SavedState struct {
    GlobalConfig GlobalConfig             `json:"globalConfig"` // isSimulated, isStopped
    Bots         map[string]BotSavedState `json:"bots"`         // per-symbol state
}

type BotSavedState struct {
    Symbol, Capital, WallSensitivity, StdThreshold, RiskThreshold, IsActive
    ActiveTrails map[string]TrailState `json:"activeTrails"` // persisted trailing positions
}
```

#### Legacy Migration
The persistence layer automatically migrates from a legacy **single-bot format** to the current multi-bot format on startup, enabling backward compatibility.

### B. Frontend State Management (Zustand)
The frontend uses **Zustand** ([`useBotStore.js`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/store/useBotStore.js)) for reactive state management. The store maintains:

- **Per-bot state map**: `bots: { AVNTUSDT: {...}, BTCUSDT: {...} }` — each containing bids, asks, priceSeries, trades, orders, position, PnL, config
- **Global state**: wsStatus, isSimulated, isStopped, logs, latencies, CPU/memory metrics
- **Trade lifecycle tracking**: Trades are tracked via `currentTradeId`, with explicit fill deduplication via `processedFills` map

The `applyMultiTelemetry` function processes the 10Hz WebSocket payload, merging position state, detecting trade opens/closes, and computing unrealized P&L.

---

## 6. Live Telemetry Pipeline (Go to React)

### A. Transmission Mechanics
The Go backend launches a dedicated background channel in [main.go](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/main.go) to package telemetry and broadcast it to the UI.

- **Transport**: Gorilla WebSockets.
- **Interval**: **100ms** (10 Hz push frequency).
- **Metric Ingestion**: Aggregates CPU and RAM stats from Go and **all Python** processes every 10 ticks (once per second). Python resource usage is calculated by `pgrep -f "strategy-python/grpc/client.py"` and summing all matching PIDs.

```go
go func() {
    ticker := time.NewTicker(100 * time.Millisecond) // 10 Hz telemetry rate
    for range ticker.C {
        tickCount++
        if tickCount%10 == 0 { // Resource metrics once per second
            goCpu, goMem = getProcessResourceUsage(goPid)
            pyCpu, pyMem = getAggregatePythonResourceUsage()
        }
        botTelemetry := botMgr.GetAllTelemetry()
        // ... collect logs, latencies, build payload
        hub.BroadcastMulti(payload)
    }
}()
```

### B. Telemetry Payload Structure
Each broadcast contains the full [`MultiTelemetryPayload`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/web/server.go#L26-L40):

| Field | Type | Description |
|---|---|---|
| `bots` | `map[string]*BotTelemetry` | Per-symbol: bids, asks, position, config, walls, orders |
| `isSimulated` / `isStopped` | bool | Global execution mode |
| `logs` | `[]string` | Last 40 timestamped log messages |
| `bybitLatencyMs` / `grpcLatencyMs` | int64 | Network latencies |
| `goCpu` / `goMem` | float64 | Go process resource usage |
| `pyCpu` / `pyMem` | float64 | Aggregate Python resource usage |
| `lastFill` | `*FillEventPayload` | Latest executed fill for UI trade rendering |
| `backtestDone` / `backtestSummary` | bool / map | Backtest results (test harness mode only) |

### C. Wall Detection in Telemetry
The Go `BotManager.GetAllTelemetry()` computes **support and resistance walls** server-side using the standard deviation method (same algorithm as the Python client):

```go
sWall := detectStrongestWall(formattedBids, bot.Config.StdThreshold, true)
rWall := detectStrongestWall(formattedAsks, bot.Config.StdThreshold, false)
```

These are included in telemetry as `supportWall` and `resistanceWall`, rendered on the TradingView chart as horizontal lines.

---

## 7. REST API Surface

The web server ([`web/server.go`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/web/server.go)) exposes the following REST endpoints:

| Endpoint | Method | Description |
|---|---|---|
| `/ws` | WS | WebSocket telemetry stream |
| `/api/config` | POST | Update global config (isSimulated, isStopped) |
| `/api/symbols` | GET | List all tradeable Bybit spot symbols (cached, with fallback) |
| `/api/bots/` | GET | List all active bots with summaries |
| `/api/bots/` | POST | Create a new bot `{ symbol, capital }` |
| `/api/bots/:SYMBOL` | DELETE | Remove a bot (kills Python, cancels orders, closes positions) |
| `/api/bots/:SYMBOL/config` | POST | Update per-bot config (capital, wallSensitivity, stdThreshold, riskThreshold, isActive) |
| `/api/bots/:SYMBOL/toggle` | POST | Toggle bot active/paused |
| `/api/bots/:SYMBOL/stop` | POST | Emergency stop: cancel all orders + close positions |
| `/api/balance` | GET | Query Bybit UNIFIED account balance |
| `/api/order` | POST | Manual order placement `{ side, symbol, price, qty }` |
| `/api/backtest/summary` | POST | Submit backtest results for UI display |

The static React build is served from `/` via `http.FileServer`.

---

## 8. gRPC Protocol Definition

The full protocol is defined in [`trading.proto`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/proto/trading.proto):

```protobuf
service TradingService {
  // Go streams MarketEvent to Python (bidirectional)
  rpc StreamMarketData(stream MarketDataRequest) returns (stream MarketEvent);
  // Python sends TradeSignal to Go, receiving OrderState (unary)
  rpc SendTradeSignal(TradeSignal) returns (OrderState);
}

message MarketEvent {
  oneof event {
    OrderBookDelta delta = 1;   // LOB snapshot/delta
    FillEvent fill = 2;          // Execution fill report
    EOFEvent eof = 3;            // End of historical data (backtest)
    ConfigEvent config = 4;      // Dynamic config update from UI
  }
}

message TradeSignal {
  enum Action { BUY=1; SELL=2; KILL_SWITCH=3; CANCEL=4; }
  enum OrderType { LIMIT=1; MARKET=2; }
  // signal_id, symbol, action, price, quantity, type, timestamp_ns
}
```

---

## 9. Test Harness & Backtester

The [`test_harness/main.go`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/test_harness/main.go) provides a **lock-step historical replay** server that replaces the live Go backend for backtesting:

- Reads JSONL historical orderbook data line-by-line
- Maintains a simulated `OrderBook` that updates with each historical frame
- Implements **queue-position-aware fill simulation**: tracks `VolumeAhead` for each limit order and fills only when volume at the price level has been consumed
- Distinguishes **maker fills** (passive volume consumption) vs **taker fills** (price crossed), applying different fee rates
- Sends `FillEvent` messages through the gRPC stream to the Python client
- Broadcasts telemetry to the Web UI for visual replay
- Sends `EOFEvent` when the historical file is fully replayed

### Mock Exchange Server
The [`mock_exchange.go`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/backend-go/exchange/mock_exchange.go) provides a local HTTP server that mimics Bybit's V5 order creation API for testing PostOnly enforcement:

- Validates that PostOnly limit orders do not cross the spread
- Returns `retCode: 110007` (Bybit's actual error code) for rejected orders
- Tracks statistics: total received, accepted, rejected orders

---

## 10. UI Elements & User Operations

### A. Rendered UI Layout
The React frontend dashboard ([`App.jsx`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/App.jsx)) renders:

1. **Header Panel**: Displays API latencies (Bybit, gRPC), process CPU/memory usage (Go + aggregate Python), connection indicators, and global simulation/stop state toggles.
2. **Bot Tab Bar**: Lists configured bots with clickable tabs for symbol selection. Includes an "Add Bot" button that opens `AddBotModal` with a searchable Bybit symbol picker.
3. **Recommendation Gauges**: Displays the three SVG gauges representing Oscillator, Moving Average, and Summary consensus zones (based on 26 computed indicators).
4. **TradingView Candlestick Chart**: Renders 300 klines with an auto-zoom lock showing the last 40 candles. Renders horizontal lines for Support Wall, Resistance Wall, Position entry price, and resting Take Profit levels.
5. **Orderbook Depth Profile** ([`OrderBookPanel.jsx`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/components/OrderBookPanel.jsx)): Displays bid/ask queues directly from the exchange with visual volume bars.
6. **Trade History** ([`TradeHistory.jsx`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/components/TradeHistory.jsx)): Shows completed trades with entry/exit prices, P&L, and duration.
7. **Unified P&L Panel** ([`UnifiedPnlPanel.jsx`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/components/UnifiedPnlPanel.jsx)): Aggregated realized + unrealized P&L across all bots.
8. **Order Requests Panel** ([`OrdersPanel.jsx`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/components/OrdersPanel.jsx)): Displays active and recently-closed exchange orders in real-time.
9. **Position Panel** ([`PositionPanel.jsx`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/components/PositionPanel.jsx)): Current open position details with unrealized P&L.
10. **Manual Order Form** ([`OrderForm.jsx`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/components/OrderForm.jsx)): Submit manual limit orders via REST API.
11. **Backtest Summary Panel** ([`BacktestSummaryPanel.jsx`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/frontend/src/components/BacktestSummaryPanel.jsx)): Displays backtest metrics when running in test harness mode.
12. **Bot Controls Panel**: Per-bot configuration sliders/inputs and emergency controls.
13. **Transaction Logs**: Real-time audit trail displaying order fill events, state machine updates, and API errors.

### B. User Actions on Frontend
Using the REST and WebSocket endpoints exposed by the Go backend, users can:
- **Add Bots**: Instantiate a new bot by searching and selecting a symbol from all active Bybit spot pairs.
- **Delete Bots**: Permanently remove bot profiles (cancels orders, closes positions, kills Python process, updates persistence).
- **Toggle Bot Status**: Play or pause bot execution instantly.
- **Adjust Configuration**: Edit variables on-the-fly, including:
  - **Capital size (USDT)**
  - **Risk Threshold** (1.5 – 5.0)
  - **Wall Sensitivity** (0.05 – 0.90)
  - **Standard Deviation Threshold** (1.0 – 5.0)
- **Switch Execution Mode**: Toggle between SIM and LIVE globally.
- **Emergency Stop**: Per-bot or global emergency stop that cancels all orders and market-closes all positions.
- **Manual Orders**: Place limit orders directly through the UI.
- **Chart Interactions**: Select timeframes (from 1s to 1D) and zoom or pan.

---

## 11. Development & Operations

### A. Startup Script ([`run_dev.sh`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/run_dev.sh))
The dev environment script handles:
1. **Port cleanup**: Kills processes occupying ports 8080, 50051, 8091, 5173
2. **Python process cleanup**: `pkill -f "strategy-python/grpc/client.py"`
3. **Frontend build**: `npm install` + `npm run build` (Vite)
4. **Go backend launch**: `DRY_RUN=true go run main.go` with all configurable env vars
5. **Graceful shutdown**: Trap handler kills Go backend + all strategy processes on Ctrl+C

### B. Environment Variables

| Variable | Default | Layer | Description |
|---|---|---|---|
| `API_KEY` / `API_SECRET` | `""` | Go | Bybit API credentials (empty = simulation) |
| `DRY_RUN` | `false` | Go | Forces simulation mode, defaults to AVNTUSDT |
| `BYBIT_BASE_URL` | `https://api-testnet.bybit.com` | Go | REST API base URL |
| `ORDERBOOK_DEPTH` | `50` | Go+Python | WS subscription depth (1/50/200/1000) |
| `ENTRY_OFFSET_PCT` | `0.10` | Python | Entry price offset from wall (%) |
| `SYMBOL` | `BTCUSDT` | Python | Per-instance trading symbol |
| `TRAILING_TP_PCT` | `0.80` | Go | Take profit distance (%) |
| `TRAILING_SL_PCT` | `0.80` | Go | Stop loss distance (%) |
| `TRAILING_OFFSET_PCT` | `0.50` | Go | Trailing offset distance (%) |

### C. Docker Support
The project includes a [`Dockerfile`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/Dockerfile) and [`docker-compose.yml`](file:///Users/lewisbernal/Documents/develop/personal/go-py-react-bot/docker-compose.yml) for containerized deployment.

### D. Project Structure

```
go-py-react-bot/
├── backend-go/                    # Go Backend
│   ├── main.go                    # Entry point, telemetry loop, gRPC server
│   ├── botmanager/                # Multi-bot orchestration
│   │   ├── bot_manager.go         # BotManager: CRUD, telemetry, emergency stop
│   │   └── bot_config.go          # BotConfig defaults & BotSummary
│   ├── exchange/                  # Bybit integration
│   │   ├── client.go              # Private REST client (orders, balance, precision)
│   │   ├── bybit.go               # Public WS connector (orderbook stream)
│   │   ├── private_ws.go          # Private WS (order execution reports)
│   │   └── mock_exchange.go       # Local mock exchange for testing
│   ├── execution/                 # Position management
│   │   ├── trailing.go            # TrailingManager FSM (TP/SL/Cancel-Replace)
│   │   └── persistence.go         # JSON state persistence + legacy migration
│   ├── grpc/                      # gRPC server
│   │   ├── server.go              # StreamMarketData + SendTradeSignal
│   │   └── trading/               # Generated protobuf Go code
│   ├── lob/                       # Limit Order Book
│   │   └── book.go                # In-memory LOB (map-based, sorted snapshots)
│   ├── web/                       # Web dashboard
│   │   └── server.go              # HTTP REST + WS hub + static file server
│   └── test_harness/              # Backtester
│       └── main.go                # Lock-step historical replay server
├── strategy-python/               # Python Strategy
│   └── grpc/
│       ├── client.py              # TradingClient: signal engine, risk mgmt
│       ├── math_utils.py          # Numba JIT: OBI, OFI, walls, wall-mid
│       ├── trading_pb2.py         # Generated protobuf Python code
│       └── trading_pb2_grpc.py    # Generated gRPC Python stubs
├── frontend/                      # React Dashboard (Vite)
│   └── src/
│       ├── App.jsx                # Main layout + WS connection
│       ├── store/useBotStore.js   # Zustand state management
│       └── components/            # 10 UI components
├── proto/trading.proto            # Protobuf definition
├── run_dev.sh                     # Dev startup script
├── run_backtester.sh              # Backtest runner
└── .env                           # API credentials
```

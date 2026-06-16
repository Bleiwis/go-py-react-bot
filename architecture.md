# Architecture Reference (Code-Aligned)

This document describes the current implementation in this repository. It is based on direct inspection of runtime code paths in Go, Python, and React.

## 1. Scope and Trading Model

- Market: Spot pairs (USDT quote), multi-symbol.
- Entry style: maker-first BUY entries using PostOnly LIMIT orders.
- Exit style: managed by Go trailing/stop state machine and emergency market exits when required.
- Process model: one Go orchestrator, one Python strategy process per symbol, one React dashboard.

## 2. Runtime Topology

```mermaid
graph TD
    BybitPub[Bybit Public WS]
    BybitPriv[Bybit Private REST and WS]
    GoMain[Go Orchestrator]
    BotMgr[BotManager per symbol]
    Trailing[TrailingManager per symbol]
    Py[Python Strategy x N]
    UI[React Dashboard]
    SHM[Shared Memory ob_shm_SYMBOL.dat]
    Replay1[Test Harness gRPC Replay]
    Replay2[ReplayEngine Offline]

    BybitPub --> GoMain
    GoMain --> BotMgr
    BotMgr --> Trailing
    BotMgr --> Py
    GoMain -->|bidi gRPC StreamMarketData| Py
    Py -->|gRPC unary SendTradeSignal| GoMain
    GoMain --> SHM
    SHM --> Py
    GoMain -->|REST and WS telemetry| UI
    GoMain --> BybitPriv
    BybitPriv --> GoMain
    Replay1 -. replaces GoMain trading path .-> Py
    Replay2 -. offline, no gRPC required .-> Py
```

## 3. Boot and Lifecycle

Main runtime entry: [backend-go/main.go](backend-go/main.go)

Startup flow:

1. Load .env if available.
2. Create shared Bybit client.
3. Build BotManager and Web hub.
4. Restore [backend-go/backend-state.json](backend-go/backend-state.json) if present.
5. Recreate bots from saved state, or create default bot BTCUSDT.
6. Start telemetry broadcast loop and HTTP server.
7. Start gRPC server on port 50051.

Important current behavior:

- Runtime is effectively non-simulated in Go main path. Global simulation toggles in web hub are currently forced to false by implementation in [backend-go/web/server.go](backend-go/web/server.go).

## 4. Multi-Bot Orchestration

Primary module: [backend-go/botmanager/bot_manager.go](backend-go/botmanager/bot_manager.go)

Per symbol BotInstance contains:

- OrderBook ([backend-go/lob/book.go](backend-go/lob/book.go))
- Bybit public connector ([backend-go/exchange/bybit.go](backend-go/exchange/bybit.go))
- Trailing manager ([backend-go/execution/trailing.go](backend-go/execution/trailing.go))
- Bot config ([backend-go/botmanager/bot_config.go](backend-go/botmanager/bot_config.go))
- Python process handle
- Shared memory writer ([backend-go/lob/shm.go](backend-go/lob/shm.go))

Default bot config:

- capital: 100.0
- wallSensitivity: 0.20
- stdThreshold: 2.5
- riskThreshold: 2.5
- isActive: false

AddBot behavior:

- Register symbol orderbook and precision fetch.
- Start public WS connector.
- Start trailing manager loop.
- Create mmap file writer for symbol.
- Spawn Python process [strategy-python/grpc/client.py](strategy-python/grpc/client.py) with SYMBOL env.

RemoveBot behavior:

- Clear trails for symbol.
- Cancel all orders for symbol.
- Emergency close filled trails with market exit.
- Kill Python process.
- Close SHM mapping.

## 5. Market Data Plane: Bybit -> Go -> Python

### 5.1 Public Orderbook Ingestion

Module: [backend-go/exchange/bybit.go](backend-go/exchange/bybit.go)

- Subscribes to topic orderbook.DEPTH.SYMBOL where DEPTH comes from ORDERBOOK_DEPTH.
- Applies snapshot/delta updates into map-based LOB.
- Tracks exchange latency from Bybit message ts.
- Reconnect loop with backoff.

Orderbook implementation: [backend-go/lob/book.go](backend-go/lob/book.go)

- Maps for bids and asks.
- Snapshot clears maps, delta mutates maps.
- Sequence and last update timestamp tracked.
- Snapshot outputs are sorted for downstream consumers.

### 5.2 gRPC Stream + Shared Memory

Live stream server: [backend-go/grpc/server.go](backend-go/grpc/server.go)

- Python sends initial MarketDataRequest with symbol.
- Go tracks gRPC latency from request timestamp.
- Poll loop every 2ms checks whether book sequence or last update changed.
- On change, Go writes full depth snapshot to SHM file and sends lightweight MarketEvent delta with symbol, ts, sequence.
- Delta payload intentionally sends nil bids/asks in live path; Python reconstructs full depth from SHM.
- Same stream also sends ConfigEvent and FillEvent.

SHM layout writer: [backend-go/lob/shm.go](backend-go/lob/shm.go)

- File name pattern: ../ob_shm_SYMBOL.dat
- Header includes seq, timestamp, bid count, ask count.
- Up to 200 levels per side, each level as two float64 values.

### 5.3 Python Consumption

Strategy stream client: [strategy-python/grpc/client.py](strategy-python/grpc/client.py)

- Maps SHM file when available and reads arrays via numpy frombuffer.
- If SHM mapping is unavailable, can fall back to protobuf delta arrays.
- Handles stream events:
  - delta: process_market_tick
  - fill: synchronize position state
  - config: update thresholds
  - eof: log end event

## 6. Trading Command Plane: Python -> Go -> Bybit

Signal entrypoint: [backend-go/grpc/server.go](backend-go/grpc/server.go)

Supported actions:

- BUY
- SELL (direct entries rejected in spot mode)
- CANCEL
- KILL_SWITCH

Guardrails before BUY:

1. Reject if there is an already filled active position for symbol.
2. Cancel any pending parent BUY trails in memory.
3. Cancel stale open BUY orders still present on exchange.

Then:

- Place order through Bybit client.
- Register trail with trailing manager.
- Return OrderState pending (or filled when client is simulated).

Execution client: [backend-go/exchange/client.go](backend-go/exchange/client.go)

- Fetches and caches symbol precision from Bybit instruments-info.
- Enforces maker filter for LIMIT orders to avoid crossing spread.
- BUY quantity is dynamically overwritten from configured USDT capital and rounded to symbol precision.
- LIMIT orders use PostOnly.
- Provides amend, cancel, cancel-all, stop-market, and emergency-market helpers.

Private execution updates: [backend-go/exchange/private_ws.go](backend-go/exchange/private_ws.go)

- Authenticates via HMAC.
- Subscribes to order topic.
- Pushes order updates to Go callback.

## 7. Trailing and Exit State Machine

Module: [backend-go/execution/trailing.go](backend-go/execution/trailing.go)

### 7.1 Main lifecycle

1. AddTrail creates trail state when entry order is accepted.
2. Wait for parent fill confirmation (or immediate fill in simulation path).
3. Place stop market order once filled.
4. Activate trailing only when gross gain exceeds fee-aware threshold:

   ActivationThresholdPct = makerFeePct + takerFeePct + minNetGainPct

5. Detect resistance wall from LOB using std-threshold rule.
6. Place initial TP limit at resistance when found.
7. Reprice TP with amend-first flow (no cancel-replace gap) with anti-churn guards.
8. Cancel TP when no resistance wall exists and hold.
9. Run local stop monitor every 200ms and force market exit when stop condition is met.

### 7.2 Amend-first and force-exit controls

Current controls include:

- Cooldown between TP reprices.
- Minimum price delta before repricing.
- Optional only-improve-fill-probability repricing rule.
- No-fill timeout for active TP order.
- Max consecutive amend failures.

If timeout or amend failure threshold is exceeded, manager can force immediate market exit and clear trail.

### 7.3 Startup and order state sync

- On start, manager performs one REST open-orders sync.
- Private WS updates feed ProcessOrderUpdate.
- Closed order history is pruned when map exceeds 50 entries.

### 7.4 Trailing env parameters (current)

| Variable | Default | Purpose |
| --- | ---: | --- |
| TRAILING_TP_PCT | 0.80 | Base TP percentage |
| TRAILING_SL_PCT | 0.80 | Base SL percentage |
| TRAILING_MAKER_FEE_PCT | 0.10 | Fee model for activation |
| TRAILING_TAKER_FEE_PCT | 0.10 | Fee model for activation |
| TRAILING_MIN_NET_PROFIT_PCT | 0.05 | Extra net gain target |
| TRAILING_RETRACE_CONFIRM_TICKS | 2 | Retrace confirmation setting |
| TRAILING_TP_REPLACE_COOLDOWN_MS | 1500 | Reprice cooldown |
| TRAILING_TP_REPLACE_MIN_TICKS | 3 | Min move before reprice |
| TRAILING_TP_ONLY_IMPROVE_FILL_PROB | true | Directional reprice filter |
| TRAILING_TP_NO_FILL_TIMEOUT_S | 120 | Timeout before force exit |
| TRAILING_TP_MAX_AMEND_FAILURES | 4 | Max amend failures |
| STD_THRESHOLD | 2.5 | Wall detection threshold |
| TRAILING_OFFSET_PCT | 0.5 | Initial trailing offset from fill |

## 8. Python Strategy Engine

Primary module: [strategy-python/grpc/client.py](strategy-python/grpc/client.py)

Math kernels: [strategy-python/grpc/math_utils.py](strategy-python/grpc/math_utils.py)

- calculate_weighted_obi
- calculate_ofi
- detect_walls
- calculate_wall_mid

Current entry signal behavior:

- BUY-only signal generation is active.
- No direct SELL entry signal generation in current strategy path.
- BUY requires positive OBI and matured buy wall.
- Entry cooldown and wall checks apply.

Pending entry protection:

- When awaiting fill, if protecting wall collapses or weakens below sensitivity, strategy sends CANCEL.

Kill-switch logic while in position:

- Minimum hold: 15s before vacuum exits are considered.
- Grace window: 10s after vacuum detected.
- OBI supportive filter can defer kill-switch.
- Additional profit-trend guard can also defer kill-switch.

Drawdown manager:

- Uses equity SMA(20) rule to reduce future size.
- Current live path updates drawdown manager in kill-switch simulation branch with a fixed negative sample.

Persistence note:

- save_state and load_state methods are currently no-op implementations in [strategy-python/grpc/client.py](strategy-python/grpc/client.py).

## 9. Frontend Architecture

Main app: [frontend/src/App.jsx](frontend/src/App.jsx)

State store: [frontend/src/store/useBotStore.js](frontend/src/store/useBotStore.js)

Chart and TA:

- [frontend/src/components/TradingViewChart.jsx](frontend/src/components/TradingViewChart.jsx)
- [frontend/src/workers/ta.worker.js](frontend/src/workers/ta.worker.js)

Current behavior:

- Connects to ws://HOST:8080/ws.
- Applies multi-bot telemetry payload into Zustand store.
- Maintains per-bot bids/asks, position, trades, orders, and price series.
- Price series deduplicates within same second and keeps up to 2500 points.
- Chart fetches Bybit klines for >= 1m intervals and merges live ticks.
- Sub-minute chart intervals are aggregated from local tick series.
- Technical recommendation gauges are computed asynchronously in a Web Worker.

## 10. Telemetry Pipeline (Go -> React)

Broadcast source: [backend-go/main.go](backend-go/main.go)

- Push cadence: every 100ms (10Hz).
- CPU/memory sampling cadence: every 50 ticks (5s).
- Balance refresh cadence: every 50 ticks (5s).
- Log ring buffer size: 40 messages.

Payload model: [backend-go/web/server.go](backend-go/web/server.go)

Fields include:

- bots telemetry map
- balances
- isSimulated, isStopped
- logs
- bybitLatencyMs, grpcLatencyMs
- goCpu/goMem, pyCpu/pyMem
- backtestDone/backtestSummary
- lastFill

Per-bot support/resistance levels are computed server-side in BotManager and included in telemetry.

## 11. REST and WS API Surface

Server module: [backend-go/web/server.go](backend-go/web/server.go)

| Endpoint | Method | Description |
| --- | --- | --- |
| /ws | WS | Telemetry stream |
| /api/symbols | GET | Spot symbols list (cached with fallback) |
| /api/config | POST | Global config update |
| /api/bots/ | GET | List bots |
| /api/bots/ | POST | Add bot |
| /api/bots/:symbol | DELETE | Remove bot |
| /api/bots/:symbol/config | POST | Update bot config |
| /api/bots/:symbol/toggle | POST | Toggle bot active |
| /api/bots/:symbol/stop | POST | Emergency stop bot |
| /api/balance | GET | Spot balance query |
| /api/order | POST | Manual order placement |
| /api/backtest/summary | POST | Publish backtest summary |

Implementation caveats:

- /api/config currently applies isStopped effectively, but simulation mode is forced off internally.
- /api/order decodes qty from JSON, while UI order form currently uses quantity field; this contract should be aligned if manual orders are expected to work reliably.

## 12. gRPC Protocol

Proto file: [proto/trading.proto](proto/trading.proto)

Service:

- StreamMarketData(stream MarketDataRequest) returns (stream MarketEvent)
- SendTradeSignal(TradeSignal) returns (OrderState)

MarketEvent oneof:

- delta
- fill
- eof
- config

TradeSignal actions:

- BUY
- SELL
- KILL_SWITCH
- CANCEL

## 13. Backtesting and Replay Paths

### 13.1 Lock-step test harness

Server: [backend-go/test_harness/main.go](backend-go/test_harness/main.go)

- Replays historical LOB frames from file.
- Simulates queue-position fills using VolumeAhead.
- Distinguishes maker vs taker fill conditions and fees.
- Streams FillEvent and EOFEvent.
- Can broadcast replay telemetry to dashboard.

Runner script: [run_backtester.sh](run_backtester.sh)

### 13.2 Offline replay engine

CLI: [strategy-python/replay/run_replay.py](strategy-python/replay/run_replay.py)

Engine: [strategy-python/replay/replay_engine.py](strategy-python/replay/replay_engine.py)

Features:

- Deterministic replay loop over jsonl market snapshots.
- Simulated order latency, market slippage, and limit order TTL.
- Fee-aware performance summary and trade classification.
- Post-kill opportunity-cost analysis (30s/60s/120s/300s windows).

## 14. Persistence and Files

- Go backend state: [backend-go/backend-state.json](backend-go/backend-state.json)
- Legacy migration and save/load logic: [backend-go/execution/persistence.go](backend-go/execution/persistence.go)
- Python per-symbol state filename exists, but save/load are currently no-op in strategy client.
- Shared memory files: ../ob_shm_SYMBOL.dat

## 15. Runtime Variables Used in Daily Dev Flow

Commonly set by [run_dev.sh](run_dev.sh):

- ORDERBOOK_DEPTH
- TELEMETRY_DEPTH
- ANALYSIS_DEPTH
- ENTRY_OFFSET_PCT
- TRAILING_OFFSET_PCT
- TRAILING_MAKER_FEE_PCT
- TRAILING_TAKER_FEE_PCT
- TRAILING_MIN_NET_PROFIT_PCT
- TRAILING_RETRACE_CONFIRM_TICKS
- REPLAY_RECORDERS_ENABLED
- REPLAY_SPEEDUP

Other key vars consumed in code:

- API_KEY, API_SECRET
- BYBIT_BASE_URL
- KILL_SWITCH_OBI_SUPPORTIVE_THRESHOLD
- KILL_SWITCH_PROFIT_DEFER_PCT
- KILL_SWITCH_PROFIT_OBI_FLOOR
- KILL_SWITCH_IGNORE_LOG_COOLDOWN_S

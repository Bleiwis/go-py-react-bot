# Exhaustive Architecture Analysis: Go-Py-React Bot

This document details the target market, component communications, data lifecycle, JIT calculations, strategy rules, and bracket execution workflows of the trading bot.

---

## 1. Focus Market & Objective

- **Target Market**: **Spot Trading Only** (principally USDT quote pairs, e.g., `MNT/USDT`, `AVNT/USDT`).
- **Strategy Focus**: **High-Frequency Market Making / Liquidity Provision** relying on **PostOnly** limit orders (Maker orders). It exploits short-term imbalances in order books while avoiding high taker fees and negative slippage.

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
```

### Communication Interfaces

1. **Bybit Public WS**: Dynamic JSON streaming of orderbook depth (levels 1 to 200).
2. **Go-Python gRPC (Port 50051)**: High-speed, low-overhead bidirectional stream transmitting structured LOB updates and receiving transaction execution signals.
3. **Go-React WebSocket (Port 8080)**: Telemetry stream for real-time order book plotting, active positions, and P&L tracking.
4. **Bybit Private WS & REST**: Authenticated HMAC-SHA256 connection streaming execution reports (order filled, cancelled) and posting REST API requests.

---

## 3. End-to-End Data Lifecycle

### Step 1: Ingestion (Go Backend)

- **Who**: `exchange.BybitConnector`
- **How**: Establishes a WebSocket connection to Bybit's public feed (e.g. `wss://stream-testnet.bybit.com/v5/public/spot`).
- **Topic**: Subscribes dynamically to the orderbook channel based on the `ORDERBOOK_DEPTH` environment variable (e.g., `orderbook.50.MNTUSDT`).
- **Frequency**: Under 10ms (whenever the order book state changes on Bybit).

### Step 2: LOB Reconstruction (Go Backend)

- **Who**: `lob.OrderBook`
- **What**: Bybit sends an initial **Snapshot** followed by subsequent **Deltas** (incremental updates showing only changed price levels).
- **How**: `OrderBook.Update` reconciles deltas using standard red-black tree insertion/deletion logic to maintain a fully synchronized local snapshot of bids and asks.

### Step 3: gRPC Streaming (Go -> Python)

- **Who**: Go `Server` -> Python `TradingClient`
- **What**: Go serializes the best $N$ levels of bids and asks into a `MarketDataResponse` protobuf message and streams it down to the active Python strategy.

### Step 4: Mathematical Modeling & JIT Processing (Python)

- **Who**: `strategy-python/grpc/client.py` and `strategy-python/grpc/math_utils.py`
- **How**: Protobuf arrays are parsed into fast NumPy float64 arrays. Heavy computation functions are decorated with Numba's `@njit(fastmath=True)` compiler to bypass the Python GIL and compile into native machine code.
- **Calculations**:
  1. **Weighted OBI (Order Book Imbalance)**:
     $$OBI = \frac{V_{bids} - V_{asks}}{V_{bids} + V_{asks}}$$
     Weighted by distance from the mid-price to measure short-term demand pressure.
  2. **OFI (Order Flow Imbalance)**:
     Measures net change in volume at the best bid/ask prices between two consecutive ticks:
     $$OFI_t = \Delta Q_{bid} - \Delta Q_{ask}$$
  3. **Wall Detection**:
     Finds price levels where order volume exceeds the historical mean by $N$ standard deviations (default `std_threshold = 2.5`):
     $$Q_{level} > \mu_Q + 2.5 \times \sigma_Q$$

### Step 5: Decision Logic (Python Strategy)

#### Rule A: Wall Maturity Filter (Anti-Spoofing)

- To prevent placing entry orders on "fake" walls that appear and vanish in milliseconds, the bot tracks wall timestamps in `self.buy_walls_history`.
- **Condition**: A buy wall must persist at a specific price for **$\ge 2.0$ seconds** before a signal can be generated.

#### Rule B: Entry Strategy

- **Long Entry (BUY)**: If $OBI > 0.35$ and a mature buy wall is present:
  - Calculate `entry_price = wall_price + entry_offset` (typically `+0.10%`).
  - If order size is small ($< 15$ USDT), send a single Limit Buy.
  - If order size is large ($\ge 15$ USDT), distribute into a **3-Layer Grid** to mitigate slippage:
    - **Layer 1 (40%)**: At $P_{\text{entry}}$
    - **Layer 2 (35%)**: At $P_{\text{entry}} - \text{Offset}$
    - **Layer 3 (25%)**: At $P_{\text{wall}}$

#### Rule C: Sudden Order Book Vacuum (Kill-Switch)

- **Condition**: If the bot is in a position, it monitors the wall supporting that position (`protecting_wall_price`).
- **Safety Rules**:
  - If the price moves in our favor (i.e. current best bid is higher than the wall price), the wall is safe (likely deeper than our snapshot depth).
  - If the price is near the wall and the wall quantity drops below **20%** of its initial volume, a vacuum is detected.
  - **Decision**: Send an emergency `KILL_SWITCH` signal immediately to Go to cancel all resting orders and market exit at whatever price is available.

#### Rule D: Drawdown Manager

- **Condition**: Tracks account equity against its 20-period Simple Moving Average (SMA).
- **Decision**: If current equity drops **5%** below its SMA(20), the drawdown manager cuts future entry quantities by **50%** to protect capital.

---

## 4. Execution & Bracket Management (Go Backend)

```mermaid
sequenceDiagram
    participant Py as Python Strategy
    participant Go as Go Backend (TrailingManager)
    participant Bybit as Bybit Exchange

    Py->>Go: Send Limit BUY Signal (gRPC)
    Go->>Bybit: Place PostOnly Limit BUY Order
    Note over Go,Bybit: Wait for Fill Confirmation...
    Bybit-->>Go: WS Private Fill Event (Filled)
    Note over Go: Initialize Bracket Order
    Go->>Bybit: Place resting Limit SELL TP Order (+0.80%)

    rect rgb(240, 240, 250)
        Note over Go: runLoop monitors Bid Price vs Stop Loss
        alt Price hits Take Profit
            Bybit-->>Go: WS Private Fill Event (Filled)
            Note over Go: Clear State (Target Profit Achieved)
        else Price drops to Stop Loss (-0.80%)
            Go->>Bybit: Cancel resting TP Limit SELL Order
            Go->>Bybit: Place Emergency Market SELL Order
            Note over Go: Clear State (Stop Loss Executed)
        end
    end
```

### Execution Rules

1. **Maker Validation**: Limits are submitted as `PostOnly` (strict Maker). Go enforces a spread filter: if a Buy Limit crosses the ask (acting as a Taker), it automatically adjusts it to the best bid to ensure it remains a resting Maker order.
2. **Bracket Management (TrailingManager)**:
   - Once the entry BUY is filled, the FSM transitions to **Bracket Order** mode.
   - **Take Profit (TP)**: A resting Limit Sell order is placed on Bybit at `EntryPrice * 1.008` (+0.80%).
   - **Stop Loss (SL)**: Go monitors the live bid price in memory. If the price falls to `EntryPrice * 0.992` (-0.80%), it cancels the resting TP order on Bybit and sends a Market Sell order (`PlaceEmergencyStopMarket`) to close the position immediately.

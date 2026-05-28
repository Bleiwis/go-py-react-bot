import sys
import os
import time
import logging
import json
import grpc
import numpy as np
import queue
from urllib import request as urllib_request
from urllib import error as urllib_error
from enum import Enum
from dataclasses import dataclass

# Set up logging format
logging.basicConfig(
    level=logging.INFO,
    format='%(asctime)s [%(levelname)s] %(message)s'
)
logger = logging.getLogger("FSMStrategyTest")

# Append directories for imports
sys.path.append(os.path.join(os.path.dirname(__file__), 'grpc'))
import trading_pb2
import trading_pb2_grpc
import math_utils

SYMBOL = os.getenv("SYMBOL", "AVNTUSDT")
TRADING_MODE = os.getenv("TRADING_MODE", "spot").strip().lower()
INITIAL_EQUITY = float(os.getenv("INITIAL_EQUITY", "100.0"))
CAPITAL_USAGE_PCT = float(os.getenv("CAPITAL_USAGE_PCT", "1.0"))
LEVERAGE = float(os.getenv("LEVERAGE", "10.0"))
MAINTENANCE_MARGIN_RATE = float(os.getenv("MAINTENANCE_MARGIN_RATE", "0.005"))
LIQUIDATION_FEE_RATE = float(os.getenv("LIQUIDATION_FEE_RATE", "0.0006"))
BACKTEST_SUMMARY_URL = os.getenv("BACKTEST_SUMMARY_URL", "http://localhost:8080/api/backtest/summary")

if TRADING_MODE == "spot":
    default_maker_fee = "0.001"   # 0.10%
    default_taker_fee = "0.001"   # 0.10%
else:
    default_maker_fee = "0.0002"  # 0.02%
    default_taker_fee = "0.00055" # 0.055%

MAKER_FEE_RATE = float(os.getenv("MAKER_FEE_RATE", default_maker_fee))
TAKER_FEE_RATE = float(os.getenv("TAKER_FEE_RATE", default_taker_fee))

SYMBOL_CONFIG_MAP = {
    "BTCUSDT": {
        "corridor_threshold": 0.0002,  # 0.02%
        "analysis_depth": 200,
    },
    "DEFAULT": {
        "corridor_threshold": 0.0035,  # 0.35%
        "analysis_depth": 200,
    },
}


def resolve_symbol_config(symbol: str):
    base = SYMBOL_CONFIG_MAP.get(symbol.upper(), SYMBOL_CONFIG_MAP["DEFAULT"]).copy()

    # Optional runtime overrides for quick A/B testing.
    if os.getenv("CORRIDOR_THRESHOLD") is not None:
        base["corridor_threshold"] = float(os.getenv("CORRIDOR_THRESHOLD"))
    if os.getenv("ANALYSIS_DEPTH") is not None:
        base["analysis_depth"] = int(os.getenv("ANALYSIS_DEPTH"))

    return base


def publish_backtest_summary(summary: dict):
    payload = json.dumps(summary).encode("utf-8")
    req = urllib_request.Request(
        BACKTEST_SUMMARY_URL,
        data=payload,
        headers={"Content-Type": "application/json"},
        method="POST",
    )

    try:
        with urllib_request.urlopen(req, timeout=2.0) as resp:
            if resp.status < 200 or resp.status >= 300:
                logger.warning("Backtest summary publish failed: HTTP %s", resp.status)
            else:
                logger.info("Backtest summary published to frontend endpoint.")
    except (urllib_error.URLError, TimeoutError, OSError) as exc:
        logger.warning("Could not publish backtest summary to frontend endpoint: %s", exc)

class FSMState(Enum):
    SCANNING = 0
    AWAITING_ENTRY = 1
    TRAILING_EXIT = 2
    STALKING = 3

@dataclass
class LOBTick:
    timestamp_ns: int
    bids_prices: np.ndarray
    bids_qtys: np.ndarray
    asks_prices: np.ndarray
    asks_qtys: np.ndarray
    mid_price: float
    obi: float
    buy_wall_idx: np.ndarray
    sell_wall_idx: np.ndarray

@dataclass
class FillEvent:
    order_id: str
    symbol: str
    side: str
    price: float
    quantity: float
    fee: float
    timestamp_ns: int

class BacktestFSM:
    def __init__(self, stub, q, symbol: str, corridor_threshold: float):
        self.stub = stub
        self.q = q
        self.symbol = symbol
        self.corridor_threshold = corridor_threshold
        self.trading_mode = TRADING_MODE
        self.effective_leverage = 1.0 if self.trading_mode == "spot" else max(0.0, LEVERAGE)
        self.enable_liquidation = self.trading_mode != "spot" and self.effective_leverage > 0.0
        self.state = FSMState.SCANNING
        
        # State variables
        self.entry_order_id = None
        self.entry_price = 0.0
        self.entry_send_time = 0
        self.protecting_wall_price = 0.0
        self.protecting_wall_qty = 0.0
        self.entry_order_qty = 0.0
        self.active_position_qty = 0.0
        self.entry_fee_paid = 0.0
        self.liquidation_price = 0.0
        
        self.exit_order_id = None
        self.exit_price = 0.0
        self.exit_send_time = 0
        
        # OFI and Stalking tracking
        self.prev_bid_price = 0.0
        self.prev_bid_qty = 0.0
        self.prev_ask_price = 0.0
        self.prev_ask_qty = 0.0
        self.ofi_history = []
        self.ofi_window_size = 5
        
        # Statistics Handler
        self.initial_equity = INITIAL_EQUITY
        self.pnl = 0.0
        self.num_trades = 0
        self.equity_history = [self.initial_equity]
        self.latencies = []  # list of virtual execution latency in milliseconds
        self.successful_entries = 0
        self.cancelled_entries = 0
        self.winning_trades = 0
        self.losing_trades = 0
        self.breakeven_trades = 0
        self.liquidations = 0
        self.total_fees_paid = 0.0
        self.total_liquidation_fees = 0.0

    def compute_entry_qty(self, entry_price: float) -> float:
        # Spot: use cash directly. Futures: use margin * leverage.
        current_equity = max(0.0, self.initial_equity + self.pnl)
        allocated_margin = current_equity * max(0.0, CAPITAL_USAGE_PCT)
        quote_notional = allocated_margin * self.effective_leverage
        if entry_price <= 0.0 or quote_notional <= 0.0:
            return 0.0

        # Four decimals aligns with existing order formatting in Go mock/live flow.
        return round(quote_notional / entry_price, 4)

    def compute_liquidation_price_long(self, entry_price: float) -> float:
        if not self.enable_liquidation:
            return 0.0

        # Simplified isolated-margin approximation for linear perps:
        # P_liq_long ~= P_entry * (1 - 1/L + mmr)
        if entry_price <= 0.0 or self.effective_leverage <= 0.0:
            return 0.0

        liq_price = entry_price * (1.0 - (1.0 / self.effective_leverage) + MAINTENANCE_MARGIN_RATE)
        return max(0.0, liq_price)

    def process_liquidation(self, liquidation_price: float, timestamp_ns: int):
        qty = self.active_position_qty
        if qty <= 0.0:
            return

        gross_pnl = (liquidation_price - self.entry_price) * qty
        exit_fee_paid = liquidation_price * qty * TAKER_FEE_RATE
        liq_fee_paid = liquidation_price * qty * LIQUIDATION_FEE_RATE
        realized_profit = gross_pnl - self.entry_fee_paid - exit_fee_paid - liq_fee_paid

        self.pnl += realized_profit
        self.num_trades += 1
        self.losing_trades += 1
        self.liquidations += 1
        self.total_fees_paid += self.entry_fee_paid + exit_fee_paid
        self.total_liquidation_fees += liq_fee_paid
        self.equity_history.append(self.initial_equity + self.pnl)

        if self.exit_order_id is not None:
            self.stub.SendTradeSignal(trading_pb2.TradeSignal(
                signal_id=self.exit_order_id,
                symbol=self.symbol,
                action=trading_pb2.TradeSignal.Action.CANCEL,
                timestamp_ns=timestamp_ns
            ))

        logger.error(
            f"💥 [RISK] LIQUIDATION TRIGGERED at {liquidation_price:.4f} | Entry={self.entry_price:.4f} | "
            f"Qty={qty:.4f} | TradePnL={realized_profit:.4f} | TotalPnL={self.pnl:.4f}"
        )

        self.entry_order_id = None
        self.exit_order_id = None
        self.active_position_qty = 0.0
        self.entry_fee_paid = 0.0
        self.liquidation_price = 0.0
        self.state = FSMState.SCANNING
        
    def process_tick(self, tick: LOBTick):
        # Calculate Level 1 OFI
        ofi = 0.0
        if self.prev_bid_price > 0.0 and len(tick.bids_prices) > 0 and len(tick.asks_prices) > 0:
            ofi = math_utils.calculate_ofi(
                self.prev_bid_price, self.prev_bid_qty, tick.bids_prices[0], tick.bids_qtys[0],
                self.prev_ask_price, self.prev_ask_qty, tick.asks_prices[0], tick.asks_qtys[0]
            )
        
        # Save current best bid/ask for next comparison
        if len(tick.bids_prices) > 0 and len(tick.asks_prices) > 0:
            self.prev_bid_price = tick.bids_prices[0]
            self.prev_bid_qty = tick.bids_qtys[0]
            self.prev_ask_price = tick.asks_prices[0]
            self.prev_ask_qty = tick.asks_qtys[0]
            
        self.ofi_history.append(ofi)
        if len(self.ofi_history) > self.ofi_window_size:
            self.ofi_history.pop(0)
            
        rolling_ofi = sum(self.ofi_history)

        if self.state == FSMState.SCANNING:
            # State 0 (ESCANEO): Calculate OBI and find buy walls
            if tick.obi > 0.35 and len(tick.buy_wall_idx) > 0:
                highest_buy_wall_idx = tick.buy_wall_idx[0]
                highest_buy_wall = tick.bids_prices[highest_buy_wall_idx]
                
                # Corridor Filter: Find nearest sell wall if it exists
                if len(tick.sell_wall_idx) > 0:
                    lowest_sell_wall_idx = tick.sell_wall_idx[0]
                    lowest_sell_wall = tick.asks_prices[lowest_sell_wall_idx]
                    corridor_width = (lowest_sell_wall - highest_buy_wall) / highest_buy_wall
                    if corridor_width < self.corridor_threshold:
                        logger.info(
                            f"🚫 [State 0] Corridor too narrow ({corridor_width*100:.3f}% < {self.corridor_threshold*100:.3f}%). "
                            f"Filtering out buy wall at {highest_buy_wall:.4f} (sell wall at {lowest_sell_wall:.4f})"
                        )
                        return
                
                # Penny jump entry price
                price = highest_buy_wall + 0.0001
                if price < tick.asks_prices[0]:
                    self.entry_price = price
                    self.protecting_wall_price = highest_buy_wall
                    self.protecting_wall_qty = tick.bids_qtys[highest_buy_wall_idx]
                    
                    logger.info(f"👀 [State 0] Buy Wall detected at {self.protecting_wall_price:.4f} (Qty={self.protecting_wall_qty:.1f}). Entering STALKING mode...")
                    self.state = FSMState.STALKING
                    
        elif self.state == FSMState.STALKING:
            # Check if wall still exists and is not collapsed
            idx = np.where(tick.bids_prices == self.protecting_wall_price)[0]
            wall_exists = len(idx) > 0
            wall_qty = tick.bids_qtys[idx[0]] if wall_exists else 0.0
            
            if not wall_exists or wall_qty < 0.20 * self.protecting_wall_qty:
                logger.warning(f"⚠️ [State 3] Protecting wall collapsed while stalking (Current Qty={wall_qty:.1f}, Initial Qty={self.protecting_wall_qty:.1f}). Reverting to SCANNING...")
                self.state = FSMState.SCANNING
                return
                
            # If sellers are active and dumping (rolling OFI < -5000), place order JIT to gain queue priority before price arrival.
            if rolling_ofi <= -5000.0:
                self.entry_order_id = f"buy_{tick.timestamp_ns}"
                self.entry_send_time = tick.timestamp_ns
                self.entry_order_qty = self.compute_entry_qty(self.entry_price)

                if self.entry_order_qty <= 0.0:
                    logger.warning("⚠️ [State 3] Skipping entry: computed dynamic quantity is 0.0 (check capital settings).")
                    self.state = FSMState.SCANNING
                    return

                logger.info(
                    f"⚡ [State 3] Active selling pressure detected (Rolling OFI={rolling_ofi:.1f}). "
                    f"Placing JIT BUY order at {self.entry_price:.4f} with dynamic qty={self.entry_order_qty:.4f}"
                )
                
                self.stub.SendTradeSignal(trading_pb2.TradeSignal(
                    signal_id=self.entry_order_id,
                    symbol=self.symbol,
                    action=trading_pb2.TradeSignal.Action.BUY,
                    price=self.entry_price,
                    quantity=self.entry_order_qty,
                    type=trading_pb2.TradeSignal.OrderType.LIMIT,
                    timestamp_ns=tick.timestamp_ns
                ))
                self.state = FSMState.AWAITING_ENTRY
                    
        elif self.state == FSMState.AWAITING_ENTRY:
            # State 1 (ESPERA DE ENTRADA): Monitor wall status
            idx = np.where(tick.bids_prices == self.protecting_wall_price)[0]
            wall_exists = len(idx) > 0
            wall_qty = tick.bids_qtys[idx[0]] if wall_exists else 0.0
            
            # Collapse conditions
            if not wall_exists or wall_qty < 0.20 * self.protecting_wall_qty:
                logger.warning(f"⚠️ [State 1] Protecting wall collapsed (Current Qty={wall_qty:.1f}, Initial Qty={self.protecting_wall_qty:.1f}). Cancelling buy order...")
                
                self.stub.SendTradeSignal(trading_pb2.TradeSignal(
                    signal_id=self.entry_order_id,
                    symbol=self.symbol,
                    action=trading_pb2.TradeSignal.Action.CANCEL,
                    timestamp_ns=tick.timestamp_ns
                ))
                self.entry_order_id = None
                self.cancelled_entries += 1
                self.state = FSMState.SCANNING

        elif self.state == FSMState.TRAILING_EXIT:
            # State 2 (TRAILING Y SALIDA): Place and trail take profit SELL order
            best_bid = tick.bids_prices[0]

            # Forced liquidation check before any TP amendment/placement.
            if self.enable_liquidation and self.liquidation_price > 0.0 and best_bid <= self.liquidation_price:
                self.process_liquidation(self.liquidation_price, tick.timestamp_ns)
                return

            target_exit_price = best_bid + 0.0002
            
            # Initial exit order
            if self.exit_order_id is None:
                self.exit_order_id = f"sell_{tick.timestamp_ns}"
                self.exit_price = target_exit_price
                self.exit_send_time = tick.timestamp_ns
                logger.info(f"📤 [State 2] Placing Take Profit SELL limit order at {self.exit_price:.4f}...")
                self.stub.SendTradeSignal(trading_pb2.TradeSignal(
                    signal_id=self.exit_order_id,
                    symbol=self.symbol,
                    action=trading_pb2.TradeSignal.Action.SELL,
                    price=self.exit_price,
                    quantity=self.active_position_qty,
                    type=trading_pb2.TradeSignal.OrderType.LIMIT,
                    timestamp_ns=tick.timestamp_ns
                ))
            elif target_exit_price > self.exit_price + 0.00005:  # trail up
                self.stub.SendTradeSignal(trading_pb2.TradeSignal(
                    signal_id=self.exit_order_id,
                    symbol=self.symbol,
                    action=trading_pb2.TradeSignal.Action.CANCEL,
                    timestamp_ns=tick.timestamp_ns
                ))
                self.exit_order_id = f"sell_{tick.timestamp_ns}"
                self.exit_price = target_exit_price
                self.exit_send_time = tick.timestamp_ns
                logger.info(f"🔄 [State 2] Trailing TP: trailing SELL limit order up to {self.exit_price:.4f}...")
                self.stub.SendTradeSignal(trading_pb2.TradeSignal(
                    signal_id=self.exit_order_id,
                    symbol=self.symbol,
                    action=trading_pb2.TradeSignal.Action.SELL,
                    price=self.exit_price,
                    quantity=self.active_position_qty,
                    type=trading_pb2.TradeSignal.OrderType.LIMIT,
                    timestamp_ns=tick.timestamp_ns
                ))

    def process_fill(self, fill: FillEvent):
        if self.state == FSMState.AWAITING_ENTRY and fill.order_id == self.entry_order_id:
            # Buy fill transitions to trailing TP
            self.entry_price = fill.price
            self.active_position_qty = fill.quantity
            self.entry_fee_paid = fill.fee if fill.fee > 0.0 else (fill.price * fill.quantity * MAKER_FEE_RATE)
            self.liquidation_price = self.compute_liquidation_price_long(self.entry_price)
            self.total_fees_paid += self.entry_fee_paid
            self.exit_order_id = None
            self.state = FSMState.TRAILING_EXIT
            self.successful_entries += 1
            
            # Record virtual queue latency
            latency_ms = (fill.timestamp_ns - self.entry_send_time) / 1_000_000
            self.latencies.append(latency_ms)
            logger.info(f"🎯 [State 1] Buy filled at {fill.price:.4f} (Queue Latency: {latency_ms:.1f}ms). Entering State 2 (TRAILING)...")
            
        elif self.state == FSMState.TRAILING_EXIT and fill.order_id == self.exit_order_id:
            # State 3 (REINICIO): Realize profits and reset to scanning
            exit_fee_paid = fill.fee if fill.fee > 0.0 else (fill.price * fill.quantity * MAKER_FEE_RATE)
            realized_profit = (fill.price - self.entry_price) * fill.quantity - self.entry_fee_paid - exit_fee_paid
            self.pnl += realized_profit
            self.num_trades += 1
            self.total_fees_paid += exit_fee_paid
            self.equity_history.append(self.initial_equity + self.pnl)

            if realized_profit > 0:
                self.winning_trades += 1
            elif realized_profit < 0:
                self.losing_trades += 1
            else:
                self.breakeven_trades += 1
            
            # Record virtual execution latency
            latency_ms = (fill.timestamp_ns - self.exit_send_time) / 1_000_000
            self.latencies.append(latency_ms)
            logger.info(f"🏆 [State 3] Exit filled at {fill.price:.4f} (Queue Latency: {latency_ms:.1f}ms)! Realized PnL: ${realized_profit:.4f} | Total PnL: ${self.pnl:.4f} | Total Trades: {self.num_trades}")
            
            self.entry_order_id = None
            self.exit_order_id = None
            self.active_position_qty = 0.0
            self.entry_fee_paid = 0.0
            self.liquidation_price = 0.0
            self.state = FSMState.SCANNING

def run_integration_test():
    target = "localhost:50051"
    symbol_cfg = resolve_symbol_config(SYMBOL)
    analysis_depth = symbol_cfg["analysis_depth"]
    corridor_threshold = symbol_cfg["corridor_threshold"]

    logger.info(
        f"Resolved symbol config | Symbol={SYMBOL} | CorridorThreshold={corridor_threshold*100:.3f}% | AnalysisDepth={analysis_depth} | "
        f"Mode={TRADING_MODE.upper()} | InitialEquity={INITIAL_EQUITY:.2f} | CapitalUsagePct={CAPITAL_USAGE_PCT*100:.1f}% | "
        f"Leverage={1.0 if TRADING_MODE == 'spot' else LEVERAGE:.2f}x | MMR={MAINTENANCE_MARGIN_RATE*100:.3f}% | "
        f"MakerFee={MAKER_FEE_RATE*100:.3f}% | TakerFee={TAKER_FEE_RATE*100:.3f}% | "
        f"LiqFee={LIQUIDATION_FEE_RATE*100:.3f}%"
    )
    
    max_message_length = 150 * 1024 * 1024
    channel_options = [
        ('grpc.max_send_message_length', max_message_length),
        ('grpc.max_receive_message_length', max_message_length)
    ]
    
    logger.info(f"Connecting to test gRPC server at {target}...")
    channel = grpc.insecure_channel(target, options=channel_options)
    
    # Wait for the channel to be ready
    connected = False
    for i in range(30):
        try:
            grpc.channel_ready_future(channel).result(timeout=1.0)
            connected = True
            logger.info("gRPC channel is ready!")
            break
        except grpc.FutureTimeoutError:
            logger.info(f"⌛ Waiting for gRPC server on {target}... (attempt {i+1}/30)")
            time.sleep(0.5)
            
    if not connected:
        logger.error(f"❌ Failed to connect to gRPC server at {target} after 30 seconds.")
        sys.exit(1)

    stub = trading_pb2_grpc.TradingServiceStub(channel)
    
    q = queue.Queue()
    q.put(trading_pb2.MarketDataRequest(symbol=SYMBOL))

    def request_generator():
        while True:
            req = q.get()
            if req is None:
                break
            yield req
    
    try:
        stream = stub.StreamMarketData(request_generator())
        fsm = BacktestFSM(stub, q, SYMBOL, corridor_threshold)
        done = False
        
        count = 0
        start_time = time.time()
        
        has_psutil = False
        try:
            import psutil
            process = psutil.Process(os.getpid())
            has_psutil = True
        except ImportError:
            pass
            
        logger.info("Subscribed to historical stream. Processing FSM state changes...")
        
        for event in stream:
            event_type = event.WhichOneof('event')
            if event_type == 'delta':
                delta = event.delta
                count += 1
                
                bids_prices = np.array([b.price for b in delta.bids], dtype=np.float64)
                bids_qtys = np.array([b.quantity for b in delta.bids], dtype=np.float64)
                asks_prices = np.array([a.price for a in delta.asks], dtype=np.float64)
                asks_qtys = np.array([a.quantity for a in delta.asks], dtype=np.float64)

                bids_prices = bids_prices[:analysis_depth]
                bids_qtys = bids_qtys[:analysis_depth]
                asks_prices = asks_prices[:analysis_depth]
                asks_qtys = asks_qtys[:analysis_depth]

                if len(bids_prices) == 0 or len(asks_prices) == 0:
                    q.put(trading_pb2.MarketDataRequest(symbol=SYMBOL))
                    continue
                
                obi = math_utils.calculate_weighted_obi(bids_prices, bids_qtys, asks_prices, asks_qtys)
                buy_wall_idx = math_utils.detect_walls(bids_prices, bids_qtys, std_threshold=2.5)
                sell_wall_idx = math_utils.detect_walls(asks_prices, asks_qtys, std_threshold=2.5)
                
                if count % 1000 == 0:
                    mem_str = ""
                    if has_psutil:
                        mem_mb = process.memory_info().rss / (1024 * 1024)
                        mem_str = f" | RAM: {mem_mb:.2f} MB"
                    
                    virtual_time_str = time.strftime('%Y-%m-%d %H:%M:%S', time.gmtime(delta.timestamp_ns / 1_000_000_000))
                    logger.info(f"Processed {count} frames | State: {fsm.state.name} | Virtual Time: {virtual_time_str} | OBI: {obi:.4f} | PnL: ${fsm.pnl:.2f}{mem_str}")
                
                # FSM Process tick
                tick = LOBTick(
                    timestamp_ns=delta.timestamp_ns,
                    bids_prices=bids_prices,
                    bids_qtys=bids_qtys,
                    asks_prices=asks_prices,
                    asks_qtys=asks_qtys,
                    mid_price=(bids_prices[0] + asks_prices[0]) / 2.0,
                    obi=obi,
                    buy_wall_idx=buy_wall_idx,
                    sell_wall_idx=sell_wall_idx
                )
                fsm.process_tick(tick)
                
                # Send confirmation for next delta
                q.put(trading_pb2.MarketDataRequest(symbol=SYMBOL))

            elif event_type == 'fill':
                fill = event.fill
                fill_evt = FillEvent(
                    order_id=fill.order_id,
                    symbol=fill.symbol,
                    side=fill.side,
                    price=fill.price,
                    quantity=fill.quantity,
                    fee=fill.fee,
                    timestamp_ns=fill.timestamp_ns
                )
                fsm.process_fill(fill_evt)
                
                # Send confirmation for next event
                q.put(trading_pb2.MarketDataRequest(symbol=SYMBOL))

            elif event_type == 'eof':
                eof = event.eof
                logger.info(f"🏁 [Client] Received EOF event from Go server! Generating Backtest Statistics Report...")
                
                # 1. Total Completed Cycles
                total_cycles = fsm.num_trades
                
                # 2. Equity Curve Calculations
                final_equity = fsm.initial_equity + fsm.pnl
                return_on_capital = (fsm.pnl / fsm.initial_equity) * 100.0
                
                # 3. Simulated Latencies
                avg_latency = np.mean(fsm.latencies) if len(fsm.latencies) > 0 else 0.0
                max_latency = np.max(fsm.latencies) if len(fsm.latencies) > 0 else 0.0
                
                # 4. Success Rate
                entry_fill_rate = 0.0
                total_attempts = fsm.successful_entries + fsm.cancelled_entries
                if total_attempts > 0:
                    entry_fill_rate = (fsm.successful_entries / total_attempts) * 100.0

                trade_win_rate = 0.0
                if fsm.num_trades > 0:
                    trade_win_rate = (fsm.winning_trades / fsm.num_trades) * 100.0

                summary = {
                    "symbol": SYMBOL,
                    "mode": TRADING_MODE,
                    "total_cycles": total_cycles,
                    "roc_pct": return_on_capital,
                    "initial_equity": fsm.initial_equity,
                    "final_equity": final_equity,
                    "realized_pnl": fsm.pnl,
                    "avg_latency_ms": avg_latency,
                    "max_latency_ms": max_latency,
                    "filled_entries": fsm.successful_entries,
                    "cancelled_entries": fsm.cancelled_entries,
                    "entry_fill_rate_pct": entry_fill_rate,
                    "winning_trades": fsm.winning_trades,
                    "losing_trades": fsm.losing_trades,
                    "breakeven_trades": fsm.breakeven_trades,
                    "trade_win_rate_pct": trade_win_rate,
                    "liquidations": fsm.liquidations,
                    "total_fees_paid": fsm.total_fees_paid,
                    "total_liquidation_fees": fsm.total_liquidation_fees,
                    "eof_total_frames": eof.total_frames,
                    "eof_timestamp_ns": eof.timestamp_ns,
                }
                
                # Print Report
                print("\n")
                print("=========================================================================")
                print("🏁                    BACKTEST PERFORMANCE REPORT                        ")
                print("=========================================================================")
                print(f"📊 Total Completed Buy/Sell Cycles: {total_cycles}")
                print(f"💰 Capital Return Rate (ROC):       {return_on_capital:.4f}%")
                print(f"📈 Initial Capital:                 ${fsm.initial_equity:.2f}")
                print(f"📈 Final Equity:                    ${final_equity:.2f}")
                print(f"💵 Total Realized Profit/Loss:      ${fsm.pnl:.4f}")
                print(f"⏱️  Average Order Queue Latency:    {avg_latency:.2f} ms")
                print(f"⏱️  Maximum Order Queue Latency:    {max_latency:.2f} ms")
                print(f"🎯 Filled Entries:                  {fsm.successful_entries}")
                print(f"🚫 Cancelled Entries (Wall Collapse): {fsm.cancelled_entries}")
                print(f"📥 Entry Fill Rate:                 {entry_fill_rate:.2f}%")
                print(f"✅ Winning Trades:                  {fsm.winning_trades}")
                print(f"❌ Losing Trades:                   {fsm.losing_trades}")
                print(f"➖ Breakeven Trades:                {fsm.breakeven_trades}")
                print(f"🏆 Trade Win Rate:                  {trade_win_rate:.2f}%")
                print(f"💥 Liquidations:                    {fsm.liquidations}")
                print(f"💸 Total Fees Paid:                 ${fsm.total_fees_paid:.4f}")
                print(f"💸 Total Liquidation Fees:          ${fsm.total_liquidation_fees:.4f}")
                print("=========================================================================")
                print("\n")

                publish_backtest_summary(summary)
                
                # Confirm EOF to unblock and allow Go to exit
                q.put(trading_pb2.MarketDataRequest(symbol=SYMBOL))
                q.put(None)
                done = True
                break

        if done:
            return

    except grpc.RpcError as e:
        logger.error(f"gRPC stream failed: {e.code()} - {e.details()}")
        sys.exit(1)
    except Exception as e:
        logger.error(f"Unexpected error: {e}")
        sys.exit(1)

if __name__ == "__main__":
    run_integration_test()

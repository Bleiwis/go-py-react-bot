import sys
import os
import time
import random
import logging
import threading
from typing import List

import grpc
import numpy as np
import json

# Replay Engine — importar módulos desde el directorio replay
_replay_dir = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "replay")
if _replay_dir not in sys.path:
    sys.path.insert(0, _replay_dir)
try:
    from market_recorder import MarketRecorder
    from event_recorder import EventRecorder
    _REPLAY_AVAILABLE = True
except ImportError as _e:
    _REPLAY_AVAILABLE = False
    logging.getLogger("TradingClient").warning(f"[Replay] Módulos de replay no disponibles: {_e}")


# Set up logging format
logging.basicConfig(
    level=logging.INFO,
    format='%(asctime)s [%(levelname)s] (%(threadName)s) %(message)s'
)
logger = logging.getLogger("TradingClient")

# Append current directory to system path for generated protobuf imports
sys.path.append(os.path.dirname(os.path.abspath(__file__)))

import trading_pb2
import trading_pb2_grpc
import math_utils

class TradingClient:
    """
    High-capacity gRPC client for the Trading System.
    Includes JIT-accelerated order book analysis, sudden order book vacuum detection,
    and a drawdown manager to reduce trade sizing.
    """
    def __init__(self, host: str = "localhost", port: int = 50051):
        self.target = f"{host}:{port}"
        self.channel = None
        self.stub = None
        self.running = False
        self.lock = threading.Lock()
        
        # Risk & Capital Protection States
        self.last_signal_time = 0.0
        self.in_position = False
        self.awaiting_fill = False
        self.entry_order_id = None
        self.protecting_wall_price = 0.0
        self.protecting_wall_initial_qty = 0.0
        self.wall_vacuum_start_time = 0.0
        self.position_open_time = 0.0
        self.active_position_side = None
        self.active_position_qty = 0.0
        self.entry_price = 0.0
        self.trailing_activated = False
        self.activation_price = 0.0
        self.max_price_seen = 0.0
        self.max_profit_pct = 0.0
        self.activation_timestamp = 0.0
        
        # Drawdown Manager
        self.equity = 1000.0
        self.equity_history: List[float] = [1000.0] * 20  # Initialize SMA(20) history
        self.base_trade_qty = 0.05
        self.current_trade_qty = self.base_trade_qty
        self.entry_offset_pct = float(os.getenv("ENTRY_OFFSET_PCT", "0.10"))
        if self.entry_offset_pct <= 0:
            self.entry_offset_pct = 0.10

        self.analysis_depth = int(os.getenv("ANALYSIS_DEPTH", "50"))
        if self.analysis_depth <= 0:
            self.analysis_depth = 50
        
        # Simulation controls for verification
        self.simulated_vacuum_trigger_time = 0.0
        
        # Max message size config matching Go (150MB)
        self.max_message_length = 150 * 1024 * 1024
        self.channel_options = [
            ('grpc.max_send_message_length', self.max_message_length),
            ('grpc.max_receive_message_length', self.max_message_length)
        ]

        self.symbol = os.getenv("SYMBOL", "BTCUSDT")
        self.state_file = f"python-state-{self.symbol}.json"
        
        # Dynamic configuration parameters
        self.wall_sensitivity = 0.20
        self.std_threshold = 2.5
        self.kill_switch_obi_supportive_threshold = float(os.getenv("KILL_SWITCH_OBI_SUPPORTIVE_THRESHOLD", "0.35"))
        # Keep disabled by default to preserve current behavior unless explicitly tuned.
        self.kill_switch_profit_defer_pct = float(os.getenv("KILL_SWITCH_PROFIT_DEFER_PCT", "999.0"))
        self.kill_switch_profit_obi_floor = float(os.getenv("KILL_SWITCH_PROFIT_OBI_FLOOR", "0.20"))
        self.kill_switch_ignore_log_cooldown_s = float(os.getenv("KILL_SWITCH_IGNORE_LOG_COOLDOWN_S", "2.0"))
        self._last_kill_switch_ignore_log_time = 0.0
        
        self.buy_walls_history = {}
        self.sell_walls_history = {}
        
        self.prev_bid_price = 0.0
        self.prev_bid_qty = 0.0
        self.prev_ask_price = 0.0
        self.prev_ask_qty = 0.0

        # Replay Engine — recorders de mercado y eventos
        self.market_recorder = None
        self.event_recorder = None
        replay_recorders_enabled = os.getenv("REPLAY_RECORDERS_ENABLED", "1") not in ("0", "false", "False")
        if _REPLAY_AVAILABLE and replay_recorders_enabled:
            try:
                self.market_recorder = MarketRecorder(self.symbol)
                self.event_recorder = EventRecorder(self.symbol)
                logger.info(f"[Replay] Recorders inicializados para {self.symbol}")
            except Exception as _re:
                logger.warning(f"[Replay] No se pudo inicializar los recorders: {_re}")
        elif not replay_recorders_enabled:
            logger.info("[Replay] Recorders desactivados por REPLAY_RECORDERS_ENABLED=0")
        
        self.is_replay = False
        self.load_state()

    def save_state(self):
        pass

    def load_state(self):
        pass

    def cancel_pending_entry(self):
        if not self.entry_order_id:
            return
        
        signal = trading_pb2.TradeSignal(
            signal_id=self.entry_order_id,
            symbol=self.symbol,
            action=trading_pb2.TradeSignal.Action.CANCEL,
            timestamp_ns=time.time_ns()
        )
        try:
            if not self.stub:
                self._connect()
            response = self.stub.SendTradeSignal(signal, timeout=3.0)
            logger.info(f"✓ Cancel request sent for pending order {self.entry_order_id}. Response: {response.message}")
        except Exception as e:
            logger.error(f"Failed to send cancel signal for {self.entry_order_id}: {e}")
            
        self.awaiting_fill = False
        self.entry_order_id = None
        self.active_position_side = None
        self.save_state()

    def _connect(self):
        """Creates a new gRPC channel and stub."""
        with self.lock:
            if self.channel:
                try:
                    self.channel.close()
                except Exception:
                    pass
            logger.info(f"Connecting to gRPC server at {self.target}...")
            self.channel = grpc.insecure_channel(self.target, options=self.channel_options)
            self.stub = trading_pb2_grpc.TradingServiceStub(self.channel)

    def send_trade_signal(self, action: str, symbol: str, price: float, quantity: float, order_type: str = "LIMIT") -> trading_pb2.OrderState:
        """
        Sends a trade signal to Go. Handles normal signals and EMERGENCY KILL_SWITCH signals.
        """
        if action == "KILL_SWITCH":
            signal_action = trading_pb2.TradeSignal.Action.KILL_SWITCH
        else:
            signal_action = trading_pb2.TradeSignal.Action.BUY if action.upper() == "BUY" else trading_pb2.TradeSignal.Action.SELL
            
        o_type = trading_pb2.TradeSignal.OrderType.LIMIT if order_type.upper() == "LIMIT" else trading_pb2.TradeSignal.OrderType.MARKET

        signal = trading_pb2.TradeSignal(
            signal_id=f"sig_{int(time.time_ns())}",
            symbol=symbol,
            action=signal_action,
            price=price,
            quantity=quantity,
            type=o_type,
            timestamp_ns=time.time_ns()
        )

        try:
            if not self.stub:
                self._connect()
                
            if action == "KILL_SWITCH":
                logger.error(f"🚨 EMERGENCY CALL: Sending KILL_SWITCH to Go for {symbol}!")
            else:
                logger.info(f"⚡ SIGNAL GENERATED: {action} {quantity} {symbol} @ {price:.2f}")
                
            response = self.stub.SendTradeSignal(signal, timeout=3.0)
            
            if action == "KILL_SWITCH":
                logger.warning(f"✓ Go Confirmed Kill-Switch Exit: {response.message}")
                self.in_position = False
                self.active_position_qty = 0.0
                self.wall_vacuum_start_time = 0.0
                self.save_state()
            else:
                logger.info(f"✓ ORDER STATE RECEIVED: ID={response.order_id}, Status={response.status}")
                # Proto values: PENDING=1, FILLED=2, PARTIALLY_FILLED=3, CANCELLED=4, REJECTED=5
                status_code = int(response.status)
                if status_code in (1, 2, 3):
                    if not self.is_replay:
                        self.awaiting_fill = True
                        self.entry_order_id = response.order_id
                        self.active_position_side = action
                    else:
                        self.in_position = True
                        self.active_position_side = action
                        self.active_position_qty = response.filled_quantity
                        self.position_open_time = time.time()
                    self.save_state()
                elif status_code in (4, 5) and not self.is_replay:
                    self.awaiting_fill = False
                    self.entry_order_id = None
                    self.active_position_side = None
                    self.save_state()
                    
            return response
        except grpc.RpcError as e:
            logger.error(f"Failed to transmit signal: {e.code()} - {e.details()}")
            return None

    def update_drawdown_manager(self, profit_or_loss: float):
        """Updates the Drawdown Manager and adjusts trade exposure."""
        self.equity += profit_or_loss
        self.equity_history.append(self.equity)
        
        # Calculate 20-period moving average of equity
        recent_history = self.equity_history[-20:]
        sma_20 = np.mean(recent_history)
        
        logger.info(f"[DRAWDOWN] Equity: {self.equity:.2f} | SMA(20): {sma_20:.2f}")
        
        # Halve the volumetric exposure if current equity falls 5% below its SMA(20)
        if self.equity < 0.95 * sma_20:
            logger.warning("[DRAWDOWN 🚨] Capital protection active! Reducing order quantity by 50%.")
            return self.base_trade_qty * 0.5
        
        return self.base_trade_qty
        
    def _entry_offset(self, mid_price: float) -> float:
        """Return entry offset as a percentage of current price."""
        return max(mid_price * (self.entry_offset_pct / 100.0), 1e-8)

    def execute_order(self, action: str, symbol: str, price: float, quantity: float, order_type: str = "LIMIT"):
        """Envia la orden. En modo replay corre sincrónicamente para mantener determinismo."""
        if not self.is_replay and action.upper() == "BUY" and (self.awaiting_fill or self.in_position):
            logger.info("Skipping BUY signal: there is already a pending or active position.")
            return

        if self.is_replay:
            self.send_trade_signal(action, symbol, price, quantity, order_type)
        else:
            threading.Thread(
                target=self.send_trade_signal,
                args=(action, symbol, price, quantity, order_type),
                daemon=True
            ).start()

    def process_market_tick(self, bids_prices, bids_qtys, asks_prices, asks_qtys, sequence_number: int, current_time: float = None):
        """Procesa una actualización del order book."""
        if current_time is None:
            current_time = time.time()
            
        if len(bids_prices) == 0 or len(asks_prices) == 0:
            return
            
        nominal_mid = (bids_prices[0] + asks_prices[0]) / 2.0
        self.current_mid = nominal_mid
        
        # Calculate OBI first so it's available for vacuum check
        obi = math_utils.calculate_weighted_obi(bids_prices, bids_qtys, asks_prices, asks_qtys)

        # Calculate OFI (Order Flow Imbalance) between consecutive states
        ofi = 0.0
        curr_bid_price = bids_prices[0]
        curr_bid_qty = bids_qtys[0]
        curr_ask_price = asks_prices[0]
        curr_ask_qty = asks_qtys[0]
        
        if self.prev_bid_price > 0.0 and self.prev_ask_price > 0.0:
            ofi = math_utils.calculate_ofi(
                self.prev_bid_price, self.prev_bid_qty, curr_bid_price, curr_bid_qty,
                self.prev_ask_price, self.prev_ask_qty, curr_ask_price, curr_ask_qty
            )
        
        self.prev_bid_price = curr_bid_price
        self.prev_bid_qty = curr_bid_qty
        self.prev_ask_price = curr_ask_price
        self.prev_ask_qty = curr_ask_qty

        # OBI / OFI Evolution Log (throttle 5s)
        if not hasattr(self, "_last_obi_log_time"):
            self._last_obi_log_time = 0.0
        if current_time - self._last_obi_log_time >= 5.0:
            self._last_obi_log_time = current_time
            logger.info(json.dumps({
                "timestamp": int(current_time),
                "obi": round(obi, 4)
            }))
        if not hasattr(self, "_last_ofi_log_time"):
            self._last_ofi_log_time = 0.0
        if current_time - self._last_ofi_log_time >= 5.0:
            self._last_ofi_log_time = current_time
            logger.info(json.dumps({
                "timestamp": int(current_time),
                "ofi": round(ofi, 4)
            }))

        # Trailing stop activation check & vacuum check
        if self.in_position:
            profit_pct = 0.0
            if self.entry_price > 0:
                if self.active_position_side == "BUY":
                    profit_pct = ((nominal_mid - self.entry_price) / self.entry_price) * 100.0
                    if self.max_price_seen == 0.0 or nominal_mid > self.max_price_seen:
                        self.max_price_seen = nominal_mid
                        logger.info(json.dumps({
                            "type": "NEW_PEAK",
                            "symbol": self.symbol,
                            "price": round(nominal_mid, 6),
                            "profit_pct": round(profit_pct, 4),
                            "timestamp": int(current_time)
                        }))
                else:
                    profit_pct = ((self.entry_price - nominal_mid) / self.entry_price) * 100.0
                    if self.max_price_seen == 0.0 or nominal_mid < self.max_price_seen:
                        self.max_price_seen = nominal_mid
                        logger.info(json.dumps({
                            "type": "NEW_PEAK",
                            "symbol": self.symbol,
                            "price": round(nominal_mid, 6),
                            "profit_pct": round(profit_pct, 4),
                            "timestamp": int(current_time)
                        }))
            self.max_profit_pct = max(self.max_profit_pct, profit_pct)
            
            maker_fee = float(os.getenv("TRAILING_MAKER_FEE_PCT", "0.10"))
            taker_fee = float(os.getenv("TRAILING_TAKER_FEE_PCT", "0.10"))
            min_net = float(os.getenv("TRAILING_MIN_NET_PROFIT_PCT", "0.05"))
            activation_pct = maker_fee + taker_fee + min_net

            if not self.trailing_activated:
                if profit_pct >= activation_pct:
                    self.trailing_activated = True
                    self.activation_timestamp = int(current_time)
                    logger.info(json.dumps({
                        "type": "TRAILING_ACTIVATED",
                        "symbol": self.symbol,
                        "entry_price": round(self.entry_price, 6),
                        "activation_price": round(self.activation_price, 6),
                        "current_price": round(nominal_mid, 6),
                        "profit_pct": round(profit_pct, 4)
                    }))
                    self.save_state()
                else:
                    # Log trailing pending (throttle 5s)
                    if not hasattr(self, "_last_pending_log_time"):
                        self._last_pending_log_time = 0.0
                    if current_time - self._last_pending_log_time >= 5.0:
                        logger.info(json.dumps({
                            "type": "TRAILING_PENDING",
                            "symbol": self.symbol,
                            "entry_price": round(self.entry_price, 6),
                            "current_price": round(nominal_mid, 6),
                            "profit_pct": round(profit_pct, 4),
                            "activation_price": round(self.activation_price, 6),
                            "activated": False
                        }))
                        self._last_pending_log_time = current_time

            # Log wall evolution (throttle 5s)
            if not hasattr(self, "_last_wall_evolution_log_time"):
                self._last_wall_evolution_log_time = 0.0
            if current_time - self._last_wall_evolution_log_time >= 5.0:
                wall_current_qty = 0.0
                tick_size = 0.0001
                if len(bids_prices) > 1:
                    tick_size = abs(bids_prices[0] - bids_prices[1])
                price_tolerance = tick_size * 3

                if self.active_position_side == "BUY":
                    if len(bids_prices) > 0 and self.protecting_wall_price >= bids_prices[-1]:
                        idx = np.where(np.abs(bids_prices - self.protecting_wall_price) <= price_tolerance)[0]
                        if len(idx) > 0:
                            wall_current_qty = bids_qtys[idx[0]]
                    else:
                        wall_current_qty = self.protecting_wall_initial_qty
                else:
                    if len(asks_prices) > 0 and self.protecting_wall_price <= asks_prices[-1]:
                        idx = np.where(np.abs(asks_prices - self.protecting_wall_price) <= price_tolerance)[0]
                        if len(idx) > 0:
                            wall_current_qty = asks_qtys[idx[0]]
                    else:
                        wall_current_qty = self.protecting_wall_initial_qty

                wall_pct_remaining = 0.0
                if self.protecting_wall_initial_qty > 0:
                    wall_pct_remaining = (wall_current_qty / self.protecting_wall_initial_qty) * 100.0

                logger.info(json.dumps({
                    "type": "WALL_EVOLUTION",
                    "symbol": self.symbol,
                    "wall_price": round(self.protecting_wall_price, 6),
                    "wall_initial_qty": round(self.protecting_wall_initial_qty, 2),
                    "wall_current_qty": round(wall_current_qty, 2),
                    "wall_pct_remaining": round(wall_pct_remaining, 1),
                    "obi": round(obi, 4),
                    "ofi": round(ofi, 4)
                }))
                self._last_wall_evolution_log_time = current_time

            if self.trailing_activated:
                self.check_vacuum(bids_prices, bids_qtys, asks_prices, asks_qtys, obi, ofi, sequence_number, current_time, nominal_mid)

        # Detect passive walls (volume spikes)
        buy_wall_idx = math_utils.detect_walls(bids_prices, bids_qtys, std_threshold=self.std_threshold)
        sell_wall_idx = math_utils.detect_walls(asks_prices, asks_qtys, std_threshold=self.std_threshold)
        
        buy_walls_p = bids_prices[buy_wall_idx]
        buy_walls_q = bids_qtys[buy_wall_idx]
        sell_walls_p = asks_prices[sell_wall_idx]
        sell_walls_q = asks_qtys[sell_wall_idx]
        
        wall_mid = math_utils.calculate_wall_mid(buy_walls_p, buy_walls_q, sell_walls_p, sell_walls_q, nominal_mid)

        # [Replay Fase 1] Grabar snapshot de mercado cada 100ms
        if self.market_recorder:
            try:
                self.market_recorder.record(
                    bids_prices, bids_qtys,
                    asks_prices, asks_qtys,
                    obi, ofi,
                    buy_walls_p, buy_walls_q,
                    sell_walls_p, sell_walls_q,
                )
            except Exception:
                pass

        # Periodic logging of analysis
        if sequence_number % 500 == 0:
            logger.info(
                f"LOB #{sequence_number} | Mid: {nominal_mid:.2f} | WallMid: {wall_mid:.2f} | OBI: {obi:.4f} | OFI: {ofi:.2f} | "
                f"Active Risk Exposure: {self.current_trade_qty:.4f}"
            )
            
        # 3. Signal Engine (Wall Maturity Filter + Order Layering)
        # Update active wall history to filter spoofing
        current_buy_wall_prices = set(buy_walls_p)
        self.buy_walls_history = {p: t for p, t in self.buy_walls_history.items() if p in current_buy_wall_prices}
        for p in buy_walls_p:
            if p not in self.buy_walls_history:
                self.buy_walls_history[p] = current_time
                
        current_sell_wall_prices = set(sell_walls_p)
        self.sell_walls_history = {p: t for p, t in self.sell_walls_history.items() if p in current_sell_wall_prices}
        for p in sell_walls_p:
            if p not in self.sell_walls_history:
                self.sell_walls_history[p] = current_time

        # Monitor pending entry order
        if self.awaiting_fill and self.entry_order_id:
            wall_still_exists = False
            wall_qty = 0.0
            if self.active_position_side == "BUY":
                if len(buy_walls_p) > 0:
                    idx = np.where(np.abs(buy_walls_p - self.protecting_wall_price) <= 1e-6)[0]
                    if len(idx) > 0:
                        wall_still_exists = True
                        wall_qty = buy_walls_q[idx[0]]
            else:
                if len(sell_walls_p) > 0:
                    idx = np.where(np.abs(sell_walls_p - self.protecting_wall_price) <= 1e-6)[0]
                    if len(idx) > 0:
                        wall_still_exists = True
                        wall_qty = sell_walls_q[idx[0]]

            if not wall_still_exists or wall_qty < self.wall_sensitivity * self.protecting_wall_initial_qty:
                logger.warning(
                    f"⚠️ Protecting wall collapsed or moved (current qty: {wall_qty:.2f}, initial: {self.protecting_wall_initial_qty:.2f}). "
                    f"Cancelling pending entry order {self.entry_order_id}."
                )
                self.cancel_pending_entry()

        if not self.in_position and not self.awaiting_fill and (current_time - self.last_signal_time > 5.0):
            # Buy Signal: Strong positive OBI + Buy Wall that has matured for >= 2.0s
            if obi > 0.35 and len(buy_walls_p) > 0:
                highest_buy_wall = np.max(buy_walls_p)
                wall_age = current_time - self.buy_walls_history.get(highest_buy_wall, current_time)
                
                if wall_age >= 2.0:
                    idx = np.where(buy_walls_p == highest_buy_wall)[0][0]
                    entry_price = highest_buy_wall + self._entry_offset(nominal_mid)
                    
                    if entry_price < asks_prices[0]:
                        self.last_signal_time = current_time
                        self.protecting_wall_price = highest_buy_wall
                        self.protecting_wall_initial_qty = buy_walls_q[idx]
                        self.save_state()

                        # [Replay Fase 2] Registrar evento BUY
                        if self.event_recorder:
                            try:
                                self.event_recorder.record_buy(
                                    symbol=self.symbol,
                                    price=entry_price,
                                    obi=obi,
                                    ofi=ofi,
                                    wall_price=float(highest_buy_wall),
                                    wall_qty=float(buy_walls_q[idx]),
                                    wall_age_s=wall_age,
                                    entry_offset=self._entry_offset(nominal_mid),
                                )
                            except Exception:
                                pass
                        
                        logger.info(f"🧱 Wall matured ({wall_age:.1f}s) at {highest_buy_wall:.6f}. Placing single buy order.")
                        self.execute_order("BUY", self.symbol, entry_price, self.current_trade_qty, "LIMIT")

    def check_vacuum(self, bids_prices, bids_qtys, asks_prices, asks_qtys, obi, ofi, sequence_number, current_time, nominal_mid):
        """Monitorea si el muro protector ha desaparecido (Kill-Switch)."""
        hold_time = current_time - self.position_open_time
        if hold_time < 15.0:
            # Skip vacuum/Kill-Switch checks during the minimum hold time
            pass
        else:
            # Find protecting wall quantity in the current orderbook
            wall_qty = 0.0
            
            # Simulate the vacuum trigger to verify functionality offline
            is_simulated_vacuum = (
                self.simulated_vacuum_trigger_time > 0 and 
                current_time >= self.simulated_vacuum_trigger_time
            )
            
            if not is_simulated_vacuum:
                # Calculate tick size dynamically from top levels
                tick_size = 0.0001
                if len(bids_prices) > 1:
                    tick_size = abs(bids_prices[0] - bids_prices[1])
                price_tolerance = tick_size * 3

                if self.active_position_side == "BUY":
                    # Long position: protecting wall is on Bids.
                    # Check if wall is within the visible snapshot range
                    if len(bids_prices) > 0 and self.protecting_wall_price >= bids_prices[-1]:
                        idx = np.where(np.abs(bids_prices - self.protecting_wall_price) <= price_tolerance)[0]
                        if len(idx) > 0:
                            wall_qty = bids_qtys[idx[0]]
                        else:
                            wall_qty = 0.0
                    else:
                        # Wall is deeper than visible snapshot (price moved up/in our favor)
                        wall_qty = self.protecting_wall_initial_qty
                else:
                    # Short position: protecting wall is on Asks.
                    # Check if wall is within the visible snapshot range
                    if len(asks_prices) > 0 and self.protecting_wall_price <= asks_prices[-1]:
                        idx = np.where(np.abs(asks_prices - self.protecting_wall_price) <= price_tolerance)[0]
                        if len(idx) > 0:
                            wall_qty = asks_qtys[idx[0]]
                        else:
                            wall_qty = 0.0
                    else:
                        # Wall is deeper than visible snapshot (price moved down/in our favor)
                        wall_qty = self.protecting_wall_initial_qty
                        
            # Trigger Kill-Switch if wall has disappeared or dropped below sensitivity
            is_vacuum = is_simulated_vacuum or (wall_qty < self.wall_sensitivity * self.protecting_wall_initial_qty)
            
            if is_vacuum:
                if self.wall_vacuum_start_time == 0.0:
                    self.wall_vacuum_start_time = current_time
                    logger.info(f"⏳ Wall vacuum/decrease detected. Starting 10s grace timer. Wall: {wall_qty:.2f} / Initial: {self.protecting_wall_initial_qty:.2f}")
                
                elapsed = current_time - self.wall_vacuum_start_time
                if elapsed >= 10.0:
                    profit_pct = 0.0
                    if self.entry_price > 0:
                        if self.active_position_side == "BUY":
                            profit_pct = ((nominal_mid - self.entry_price) / self.entry_price) * 100.0
                        else:
                            profit_pct = ((self.entry_price - nominal_mid) / self.entry_price) * 100.0

                    # Check if OBI is supportive of keeping the position
                    is_obi_supportive = False
                    if self.active_position_side == "BUY" and obi > self.kill_switch_obi_supportive_threshold:
                        is_obi_supportive = True
                    elif self.active_position_side == "SELL" and obi < -self.kill_switch_obi_supportive_threshold:
                        is_obi_supportive = True

                    # In strong-profit scenarios, defer emergency exits if microstructure is still supportive.
                    is_profit_trend_guard = (
                        self.active_position_side == "BUY"
                        and profit_pct >= self.kill_switch_profit_defer_pct
                        and obi >= self.kill_switch_profit_obi_floor
                    )
                    
                    if is_obi_supportive or is_profit_trend_guard:
                        if current_time - self._last_kill_switch_ignore_log_time >= self.kill_switch_ignore_log_cooldown_s:
                            if is_profit_trend_guard and not is_obi_supportive:
                                logger.info(
                                    "ℹ️ Deferring KILL_SWITCH by profit-trend guard "
                                    f"(profit_pct={profit_pct:.4f}, obi={obi:.4f}, "
                                    f"defer_profit={self.kill_switch_profit_defer_pct:.2f}, obi_floor={self.kill_switch_profit_obi_floor:.2f})."
                                )
                            else:
                                logger.info(
                                    "ℹ️ Wall vacuum elapsed 10s, but OBI is supportive "
                                    f"(obi={obi:.4f}, threshold={self.kill_switch_obi_supportive_threshold:.2f}). Ignoring KILL_SWITCH."
                                )
                            self._last_kill_switch_ignore_log_time = current_time
                    else:
                        logger.warning(
                            "EXIT CHECK | "
                            f"OBI={obi:.4f} "
                            f"OFI={ofi:.4f} "
                            f"DeltaSeq={sequence_number} "
                            f"WallQty={wall_qty:.2f} "
                            f"WallInitial={self.protecting_wall_initial_qty:.2f} | "
                            "KILL_SWITCH FIRED symbol=%s | Method=run_loop | Params=(wall_before=%s, wall_after=%s, sensitivity=%s, simulated_vacuum=%s, elapsed=%.2fs, obi=%.4f)",
                            self.symbol,
                            self.protecting_wall_initial_qty,
                            wall_qty,
                            self.wall_sensitivity,
                            is_simulated_vacuum,
                            elapsed,
                            obi,
                        )
                        logger.error(f"🚨 SUDDEN ORDER BOOK VACUUM DETECTED! Protecting wall at {self.protecting_wall_price} disappeared or dropped from {self.protecting_wall_initial_qty} to {wall_qty} for >= 10s!")

                        # Log Candidate and Triggered
                        wall_pct_remaining = 0.0
                        if self.protecting_wall_initial_qty > 0:
                            wall_pct_remaining = (wall_qty / self.protecting_wall_initial_qty) * 100.0
                        logger.info(json.dumps({
                            "type": "KILL_SWITCH_CANDIDATE",
                            "symbol": self.symbol,
                            "obi": round(obi, 4),
                            "ofi": round(ofi, 4),
                            "wall_initial_qty": round(self.protecting_wall_initial_qty, 2),
                            "wall_current_qty": round(wall_qty, 2),
                            "wall_pct_remaining": round(wall_pct_remaining, 1),
                            "profit_pct": round(profit_pct, 4),
                            "trailing_activated": self.trailing_activated
                        }))

                        logger.info(json.dumps({
                            "type": "KILL_SWITCH_TRIGGERED",
                            "symbol": self.symbol,
                            "reason": "WALL_VACUUM",
                            "obi": round(obi, 4),
                            "ofi": round(ofi, 4),
                            "profit_pct": round(profit_pct, 4)
                        }))

                        # [Replay Fase 3] Audit Black Box
                        if self.event_recorder:
                            try:
                                self.event_recorder.record_audit_snapshot(
                                    symbol=self.symbol,
                                    obi=obi,
                                    ofi=ofi,
                                    wall_price=self.protecting_wall_price,
                                    wall_qty=wall_qty,
                                    wall_initial_qty=self.protecting_wall_initial_qty,
                                    kill_switch_candidate=True,
                                    elapsed_s=elapsed,
                                    hold_time_s=current_time - self.position_open_time,
                                    active_position_side=self.active_position_side,
                                    active_position_qty=self.active_position_qty,
                                    wall_sensitivity=self.wall_sensitivity,
                                    is_simulated_vacuum=is_simulated_vacuum,
                                )
                                # [Replay Fase 2] Evento KILL_SWITCH
                                self.event_recorder.record_kill_switch(
                                    symbol=self.symbol,
                                    obi=obi,
                                    ofi=ofi,
                                    wall_price=self.protecting_wall_price,
                                    wall_qty=wall_qty,
                                    wall_initial=self.protecting_wall_initial_qty,
                                    elapsed_s=elapsed,
                                )
                            except Exception:
                                pass

                        self.simulated_vacuum_trigger_time = 0.0
                        self.wall_vacuum_start_time = 0.0
                        # Dispatch Emergency exit signal
                        self.execute_order("KILL_SWITCH", self.symbol, 0.0, self.active_position_qty)
                        
                        # Simulate a losing emergency trade outcome (-60 USDT) to test Drawdown Manager
                        self.current_trade_qty = self.update_drawdown_manager(-60.0)
                        return
            else:
                # Wall recovered or is healthy, reset timer
                if self.wall_vacuum_start_time > 0.0:
                    logger.info(f"✅ Wall recovered ({wall_qty:.2f}). Resetting grace timer.")
                    self.wall_vacuum_start_time = 0.0

    def start_market_data_stream(self, symbol: str):
        """
        Subscribes to market data streaming from Go.
        Processes depth information, runs math JIT models, and checks risk constraints.
        """
        self.running = True
        
        # Exponential backoff parameters
        initial_backoff = 0.5
        max_backoff = 60.0
        backoff = initial_backoff
        
        # Active trade sizing
        current_trade_qty = self.base_trade_qty
        
        while self.running:
            if os.getppid() == 1:
                logger.warning("Parent process died (adopted by init/PID 1). Exiting strategy client.")
                self.running = False
                break

            shm_file_path = f"../ob_shm_{symbol}.dat"
            shm_file = None
            shm_mem = None

            # Wait for backing file to exist
            for _ in range(30):
                if os.path.exists(shm_file_path):
                    break
                time.sleep(0.1)

            try:
                import mmap
                try:
                    shm_file = open(shm_file_path, "r+b")
                    shm_mem = mmap.mmap(shm_file.fileno(), 0)
                    logger.info(f"Memory mapped {shm_file_path} successfully.")
                except Exception as e:
                    logger.error(f"Failed to map shared memory file {shm_file_path}: {e}")

                self._connect()
                logger.info(f"Subscribing to MarketData stream for {symbol}...")

                def request_iter():
                    # Bidi stream: send initial subscription and keep stream open.
                    yield trading_pb2.MarketDataRequest(symbol=symbol, timestamp_ns=time.time_ns())
                    while self.running:
                        time.sleep(1.0)
                        yield trading_pb2.MarketDataRequest(symbol="", timestamp_ns=time.time_ns())
                
                # Stream iteration
                stream = self.stub.StreamMarketData(request_iter())
                
                for event in stream:
                    if not self.running:
                        break

                    if event.HasField("delta"):
                        delta = event.delta
                    elif event.HasField("fill"):
                        fill = event.fill
                        logger.info(
                            f"Fill event received | Order={fill.order_id} {fill.side} {fill.quantity:.4f} {fill.symbol} @ {fill.price:.6f}"
                        )
                        # Sync Python state with Go order updates
                        side_upper = fill.side.upper()
                        if side_upper == "BUY":
                            self.in_position = True
                            self.awaiting_fill = False
                            self.entry_order_id = None
                            self.active_position_side = "BUY"
                            self.active_position_qty = fill.quantity
                            self.entry_price = fill.price
                            self.trailing_activated = False
                            self.position_open_time = time.time()
                            self.save_state()
                            # [Replay] Registrar fill de compra
                            if self.event_recorder:
                                try:
                                    self.event_recorder.record_fill(fill.symbol, "BUY", fill.price, fill.quantity)
                                except Exception:
                                    pass
                        elif side_upper == "SELL":
                            self.in_position = False
                            self.awaiting_fill = False
                            self.entry_order_id = None
                            self.active_position_side = None
                            self.active_position_qty = 0.0
                            self.entry_price = 0.0
                            self.trailing_activated = False
                            self.wall_vacuum_start_time = 0.0
                            self.save_state()
                            # [Replay] Registrar fill de venta
                            if self.event_recorder:
                                try:
                                    self.event_recorder.record_fill(fill.symbol, "SELL", fill.price, fill.quantity)
                                except Exception:
                                    pass
                        continue
                    elif event.HasField("eof"):
                        logger.info("EOF event received from backend stream")
                        continue
                    elif event.HasField("config"):
                        config = event.config
                        self.wall_sensitivity = config.wall_sensitivity
                        self.std_threshold = config.std_threshold
                        logger.info(f"⚙️ Dynamic Config: wall_sensitivity={self.wall_sensitivity:.2f}, std_threshold={self.std_threshold:.2f}")
                        continue
                    else:
                        continue

                    # Reset backoff upon successful receipt of messages
                    if backoff != initial_backoff:
                        logger.info("Reconnection successful, resetting backoff timer.")
                        backoff = initial_backoff
                    
                    # Convert protocol buffers lists to fast numpy arrays
                    if shm_mem:
                        level_dtype = np.dtype([('price', 'f8'), ('quantity', 'f8')])
                        bids_count = np.frombuffer(shm_mem, dtype=np.int32, count=1, offset=16)[0]
                        asks_count = np.frombuffer(shm_mem, dtype=np.int32, count=1, offset=20)[0]

                        n_bids = int(min(max(bids_count, 0), self.analysis_depth))
                        n_asks = int(min(max(asks_count, 0), self.analysis_depth))

                        bids_data = np.frombuffer(shm_mem, dtype=level_dtype, count=n_bids, offset=24)
                        asks_data = np.frombuffer(shm_mem, dtype=level_dtype, count=n_asks, offset=3224)
                        
                        bids_prices = bids_data['price'].copy()
                        bids_qtys = bids_data['quantity'].copy()
                        asks_prices = asks_data['price'].copy()
                        asks_qtys = asks_data['quantity'].copy()
                    else:
                        bids_prices = np.array([b.price for b in delta.bids], dtype=np.float64)
                        bids_qtys = np.array([b.quantity for b in delta.bids], dtype=np.float64)
                        asks_prices = np.array([a.price for a in delta.asks], dtype=np.float64)
                        asks_qtys = np.array([a.quantity for a in delta.asks], dtype=np.float64)
                    
                    if len(bids_prices) == 0 or len(asks_prices) == 0:
                        continue
                    
                    self.process_market_tick(bids_prices, bids_qtys, asks_prices, asks_qtys, delta.sequence_number)
                        
            except grpc.RpcError as e:
                if not self.running or os.getppid() == 1:
                    break
                logger.error(f"Stream error: {e.code()} - {e.details()}")
            except Exception as e:
                if not self.running or os.getppid() == 1:
                    break
                logger.error(f"Unexpected connection issue: {e}")
            finally:
                if shm_mem:
                    shm_mem.close()
                if shm_file:
                    shm_file.close()
            
            # Backoff before reconnecting
            if os.getppid() == 1:
                logger.warning("Parent process died (adopted by init/PID 1). Exiting strategy client.")
                self.running = False
                break
            logger.info(f"Reconnecting in {backoff:.2f} seconds (exponential backoff)...")
            time.sleep(backoff)
            backoff = min(max_backoff, backoff * 2.0) + random.uniform(0, 0.5)

    def stop(self):
        """Stops the market data stream loop and closes open channel."""
        self.running = False
        if self.channel:
            self.channel.close()
            logger.info("Client connection closed.")
        # Cerrar recorders de replay
        if self.market_recorder:
            self.market_recorder.close()
        if self.event_recorder:
            self.event_recorder.close()

if __name__ == "__main__":
    client = TradingClient()
    
    symbol = os.getenv("SYMBOL", "BTCUSDT")
    # Spawn the stream receiver in a separate daemon thread
    stream_thread = threading.Thread(
        target=client.start_market_data_stream, 
        args=(symbol,), 
        name="MarketDataStream",
        daemon=True
    )
    stream_thread.start()
    
    # Keep main thread alive
    try:
        while True:
            time.sleep(1)
    except KeyboardInterrupt:
        logger.info("Stopping client...")
        client.stop()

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
        self.protecting_wall_price = 0.0
        self.protecting_wall_initial_qty = 0.0
        self.active_position_side = None
        self.active_position_qty = 0.0
        
        # Drawdown Manager
        self.equity = 1000.0
        self.equity_history: List[float] = [1000.0] * 20  # Initialize SMA(20) history
        self.base_trade_qty = 0.05
        self.entry_offset_pct = float(os.getenv("ENTRY_OFFSET_PCT", "0.10"))
        if self.entry_offset_pct <= 0:
            self.entry_offset_pct = 0.10
        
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
        
        self.buy_walls_history = {}
        self.sell_walls_history = {}
        
        self.prev_bid_price = 0.0
        self.prev_bid_qty = 0.0
        self.prev_ask_price = 0.0
        self.prev_ask_qty = 0.0
        
        self.load_state()

    def save_state(self):
        state = {
            "last_signal_time": self.last_signal_time,
            "in_position": self.in_position,
            "protecting_wall_price": self.protecting_wall_price,
            "protecting_wall_initial_qty": self.protecting_wall_initial_qty,
            "active_position_side": self.active_position_side,
            "active_position_qty": self.active_position_qty,
        }
        try:
            with open(self.state_file, "w") as f:
                json.dump(state, f, indent=2)
            logger.info("Saved FSM state to disk successfully.")
        except Exception as e:
            logger.error(f"Failed to save FSM state to disk: {e}")

    def load_state(self):
        if not os.path.exists(self.state_file):
            return
        try:
            with open(self.state_file, "r") as f:
                state = json.load(f)
            self.last_signal_time = state.get("last_signal_time", 0.0)
            self.in_position = state.get("in_position", False)
            self.protecting_wall_price = state.get("protecting_wall_price", 0.0)
            self.protecting_wall_initial_qty = state.get("protecting_wall_initial_qty", 0.0)
            self.active_position_side = state.get("active_position_side", None)
            self.active_position_qty = state.get("active_position_qty", 0.0)
            logger.info(f"Loaded FSM state from disk successfully. In Position: {self.in_position}")
        except Exception as e:
            logger.error(f"Failed to load FSM state from disk: {e}")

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
                self.save_state()
            else:
                logger.info(f"✓ ORDER STATE RECEIVED: ID={response.order_id}, Status={response.status}")
                if response.status == trading_pb2.OrderState.Status.FILLED:
                    self.in_position = True
                    self.active_position_side = action
                    self.active_position_qty = response.filled_quantity
                    # # Automatically schedule a simulated vacuum in 3.5 seconds to demonstrate risk protocols
                    # self.simulated_vacuum_trigger_time = time.time() + 3.5
                    # logger.info(f"[RISK TESTING] Scheduled artificial Order Book Vacuum in 3.5s")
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
                            self.active_position_side = "BUY"
                            self.active_position_qty = fill.quantity
                            self.save_state()
                        elif side_upper == "SELL":
                            self.in_position = False
                            self.active_position_side = None
                            self.active_position_qty = 0.0
                            self.save_state()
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
                        
                        bids_data = np.frombuffer(shm_mem, dtype=level_dtype, count=int(bids_count), offset=24)
                        asks_data = np.frombuffer(shm_mem, dtype=level_dtype, count=int(asks_count), offset=3224)
                        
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
                        
                    nominal_mid = (bids_prices[0] + asks_prices[0]) / 2.0
                    
                    # 1. Check Sudden Order Book Vacuum (Kill-Switch)
                    if self.in_position:
                        # Find protecting wall quantity in the current orderbook
                        wall_qty = 0.0
                        
                        # Simulate the vacuum trigger to verify functionality offline
                        is_simulated_vacuum = (
                            self.simulated_vacuum_trigger_time > 0 and 
                            time.time() >= self.simulated_vacuum_trigger_time
                        )
                        
                        if not is_simulated_vacuum:
                            if self.active_position_side == "BUY":
                                # Long position: protecting wall is on Bids.
                                # Check if wall is within the visible snapshot range
                                if len(bids_prices) > 0 and self.protecting_wall_price >= bids_prices[-1]:
                                    idx = np.where(bids_prices == self.protecting_wall_price)[0]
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
                                    idx = np.where(asks_prices == self.protecting_wall_price)[0]
                                    if len(idx) > 0:
                                        wall_qty = asks_qtys[idx[0]]
                                    else:
                                        wall_qty = 0.0
                                else:
                                    # Wall is deeper than visible snapshot (price moved down/in our favor)
                                    wall_qty = self.protecting_wall_initial_qty
                                    
                        # Trigger Kill-Switch if wall drops by > 80% (or triggers simulated hazard)
                        if is_simulated_vacuum or (wall_qty < self.wall_sensitivity * self.protecting_wall_initial_qty):
                            logger.error(f"🚨 SUDDEN ORDER BOOK VACUUM DETECTED! Protecting wall at {self.protecting_wall_price} disappeared or dropped from {self.protecting_wall_initial_qty} to {wall_qty}!")
                            self.simulated_vacuum_trigger_time = 0.0
                            # Dispatch Emergency exit signal
                            self.send_trade_signal("KILL_SWITCH", symbol, 0.0, self.active_position_qty)
                            
                            # Simulate a losing emergency trade outcome (-45 USDT) to test Drawdown Manager
                            current_trade_qty = self.update_drawdown_manager(-60.0)
                            continue
                    
                    # 2. Run JIT-compiled analysis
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

                    # Detect passive walls (volume spikes)
                    buy_wall_idx = math_utils.detect_walls(bids_prices, bids_qtys, std_threshold=self.std_threshold)
                    sell_wall_idx = math_utils.detect_walls(asks_prices, asks_qtys, std_threshold=self.std_threshold)
                    
                    buy_walls_p = bids_prices[buy_wall_idx]
                    buy_walls_q = bids_qtys[buy_wall_idx]
                    sell_walls_p = asks_prices[sell_wall_idx]
                    sell_walls_q = asks_qtys[sell_wall_idx]
                    
                    wall_mid = math_utils.calculate_wall_mid(buy_walls_p, buy_walls_q, sell_walls_p, sell_walls_q, nominal_mid)
                    
                    # Periodic logging of analysis
                    if delta.sequence_number % 500 == 0:
                        logger.info(
                            f"LOB #{delta.sequence_number} | Mid: {nominal_mid:.2f} | WallMid: {wall_mid:.2f} | OBI: {obi:.4f} | OFI: {ofi:.2f} | "
                            f"Active Risk Exposure: {current_trade_qty:.4f}"
                        )
                        
                    # 3. Signal Engine (Wall Maturity Filter + Order Layering)
                    now = time.time()
                    
                    # Update active wall history to filter spoofing
                    current_buy_wall_prices = set(buy_walls_p)
                    self.buy_walls_history = {p: t for p, t in self.buy_walls_history.items() if p in current_buy_wall_prices}
                    for p in buy_walls_p:
                        if p not in self.buy_walls_history:
                            self.buy_walls_history[p] = now
                            
                    current_sell_wall_prices = set(sell_walls_p)
                    self.sell_walls_history = {p: t for p, t in self.sell_walls_history.items() if p in current_sell_wall_prices}
                    for p in sell_walls_p:
                        if p not in self.sell_walls_history:
                            self.sell_walls_history[p] = now

                    if not self.in_position and (now - self.last_signal_time > 5.0):
                        # Buy Signal: Strong positive OBI + Buy Wall that has matured for >= 2.0s
                        if obi > 0.35 and len(buy_walls_p) > 0:
                            highest_buy_wall = np.max(buy_walls_p)
                            wall_age = now - self.buy_walls_history.get(highest_buy_wall, now)
                            
                            if wall_age >= 2.0:
                                idx = np.where(buy_walls_p == highest_buy_wall)[0][0]
                                entry_price = highest_buy_wall + self._entry_offset(nominal_mid)
                                
                                if entry_price < asks_prices[0]:
                                    self.last_signal_time = now
                                    self.protecting_wall_price = highest_buy_wall
                                    self.protecting_wall_initial_qty = buy_walls_q[idx]
                                    self.save_state()
                                    
                                    total_val = entry_price * current_trade_qty
                                    if total_val >= 15.0:
                                        logger.info(f"🧱 Wall matured ({wall_age:.1f}s) at {highest_buy_wall:.6f}. Placing 3 layered buy orders.")
                                        layers = [
                                            (entry_price, current_trade_qty * 0.40),
                                            (entry_price - self._entry_offset(nominal_mid), current_trade_qty * 0.35),
                                            (highest_buy_wall, current_trade_qty * 0.25)
                                        ]
                                        for lp, lq in layers:
                                            threading.Thread(
                                                target=self.send_trade_signal,
                                                args=("BUY", delta.symbol, lp, lq, "LIMIT"),
                                                daemon=True
                                            ).start()
                                    else:
                                        logger.info(f"🧱 Wall matured ({wall_age:.1f}s) at {highest_buy_wall:.6f}. Placing single buy order.")
                                        threading.Thread(
                                            target=self.send_trade_signal,
                                            args=("BUY", delta.symbol, entry_price, current_trade_qty, "LIMIT"),
                                            daemon=True
                                        ).start()
                                        
                        # Sell Signal: Strong negative OBI + Sell Wall that has matured for >= 2.0s
                        elif obi < -0.35 and len(sell_walls_p) > 0:
                            lowest_sell_wall = np.min(sell_walls_p)
                            wall_age = now - self.sell_walls_history.get(lowest_sell_wall, now)
                            
                            if wall_age >= 2.0:
                                idx = np.where(sell_walls_p == lowest_sell_wall)[0][0]
                                entry_price = lowest_sell_wall - self._entry_offset(nominal_mid)
                                
                                if entry_price > bids_prices[0]:
                                    self.last_signal_time = now
                                    self.protecting_wall_price = lowest_sell_wall
                                    self.protecting_wall_initial_qty = sell_walls_q[idx]
                                    self.save_state()
                                    
                                    total_val = entry_price * current_trade_qty
                                    if total_val >= 15.0:
                                        logger.info(f"🧱 Wall matured ({wall_age:.1f}s) at {lowest_sell_wall:.6f}. Placing 3 layered sell orders.")
                                        layers = [
                                            (entry_price, current_trade_qty * 0.40),
                                            (entry_price + self._entry_offset(nominal_mid), current_trade_qty * 0.35),
                                            (lowest_sell_wall, current_trade_qty * 0.25)
                                        ]
                                        for lp, lq in layers:
                                            threading.Thread(
                                                target=self.send_trade_signal,
                                                args=("SELL", delta.symbol, lp, lq, "LIMIT"),
                                                daemon=True
                                            ).start()
                                    else:
                                        logger.info(f"🧱 Wall matured ({wall_age:.1f}s) at {lowest_sell_wall:.6f}. Placing single sell order.")
                                        threading.Thread(
                                            target=self.send_trade_signal,
                                            args=("SELL", delta.symbol, entry_price, current_trade_qty, "LIMIT"),
                                            daemon=True
                                        ).start()
                        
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

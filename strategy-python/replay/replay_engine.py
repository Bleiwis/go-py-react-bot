import sys
import os
import json
import time
import logging
from typing import List, Dict, Optional

import numpy as np

# Alinear imports para que apunte al directorio grpc de la estrategia
_grpc_dir = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "grpc")
if _grpc_dir not in sys.path:
    sys.path.insert(0, _grpc_dir)

from client import TradingClient
import trading_pb2

logger = logging.getLogger("ReplayEngine")

class ReplayTradingClient(TradingClient):
    """
    Subclase de TradingClient modificada para ejecutar en modo replay sin gRPC
    y simular el matching de órdenes.
    """
    def __init__(
        self,
        symbol: str,
        order_latency_ms: float = 0.0,
        market_slippage_bps: float = 0.0,
        limit_ttl_s: float = 120.0,
    ):
        # Evitar que gRPC corra en el init
        self.is_replay = True
        super().__init__(host="localhost", port=0)
        # TradingClient.__init__ sets is_replay=False by default; force replay mode
        # here so execute_order runs synchronously and deterministically.
        self.is_replay = True
        self.symbol = symbol
        self.state_file = f"python-state-replay-{self.symbol}.json"
        
        # Limpiar/inicializar estado para simulación
        self.in_position = False
        self.protecting_wall_price = 0.0
        self.protecting_wall_initial_qty = 0.0
        self.wall_vacuum_start_time = 0.0
        self.position_open_time = 0.0
        self.active_position_side = None
        self.active_position_qty = 0.0
        self.equity = 1000.0
        self.equity_history = [1000.0] * 20
        self.current_trade_qty = self.base_trade_qty
        
        # Guardar estado inicial
        self.save_state()

        # Almacenar órdenes mock pendientes
        self.pending_orders: List[Dict] = []
        self.events_recorded_during_replay = []
        self.completed_trades_stats = []
        self.post_kill_trackers = []
        self.post_kill_analyses = []
        self.order_latency_s = max(float(order_latency_ms), 0.0) / 1000.0
        self.market_slippage_bps = max(float(market_slippage_bps), 0.0)
        self.limit_ttl_s = max(float(limit_ttl_s), 0.0)
        self.limit_orders_submitted = 0
        self.limit_orders_expired = 0
        self.limit_orders_canceled_eod = 0
        self.limit_orders_filled = 0
        self.market_orders_filled = 0
        self.last_best_bid = 0.0
        self.last_best_ask = 0.0

    def _connect(self):
        # No-op en replay
        pass

    def _apply_adverse_slippage(self, side: str, price: float) -> float:
        if price <= 0.0:
            return price
        slip = self.market_slippage_bps / 10000.0
        if side == "BUY":
            return price * (1.0 + slip)
        return price * (1.0 - slip)

    def _record_buy_fill(self, fill_price: float, quantity: float, current_sim_time: float):
        self.in_position = True
        self.active_position_side = "BUY"
        self.active_position_qty = quantity
        self.entry_price = fill_price
        self.position_open_time = current_sim_time

        self.max_price_seen = fill_price
        self.max_profit_pct = 0.0
        self.activation_timestamp = 0.0
        maker_fee = float(os.getenv("TRAILING_MAKER_FEE_PCT", "0.10"))
        taker_fee = float(os.getenv("TRAILING_TAKER_FEE_PCT", "0.10"))
        min_net = float(os.getenv("TRAILING_MIN_NET_PROFIT_PCT", "0.05"))
        activation_pct = maker_fee + taker_fee + min_net
        self.activation_price = fill_price * (1.0 + activation_pct / 100.0)

        self.save_state()
        if self.event_recorder:
            try:
                self.event_recorder.record_fill(self.symbol, "BUY", fill_price, quantity)
            except Exception:
                pass

        self.events_recorded_during_replay.append({
            "type": "FILL_BUY",
            "timestamp": current_sim_time,
            "price": fill_price,
            "qty": quantity
        })

    def _record_sell_fill(self, fill_price: float, quantity: float, current_sim_time: float, exit_reason: str):
        holding_seconds = current_sim_time - self.position_open_time

        profit_pct = 0.0
        if self.entry_price > 0:
            if self.active_position_side == "BUY":
                profit_pct = ((fill_price - self.entry_price) / self.entry_price) * 100.0
            else:
                profit_pct = ((self.entry_price - fill_price) / self.entry_price) * 100.0

        exit_log = {
            "type": "EXIT",
            "symbol": self.symbol,
            "entry_price": round(self.entry_price, 6),
            "exit_price": round(fill_price, 6),
            "max_price_seen": round(self.max_price_seen, 6),
            "max_profit_pct": round(self.max_profit_pct, 4),
            "profit_pct": round(profit_pct, 4),
            "holding_seconds": round(holding_seconds, 2),
            "trailing_activated": self.trailing_activated,
            "exit_reason": exit_reason
        }
        logger.info(json.dumps(exit_log))

        capture_ratio = 0.0
        if self.max_profit_pct > 0:
            capture_ratio = profit_pct / self.max_profit_pct

        self.completed_trades_stats.append({
            "side": self.active_position_side or "BUY",
            "entry_price": self.entry_price,
            "exit_price": fill_price,
            "holding_seconds": holding_seconds,
            "max_profit_pct": self.max_profit_pct,
            "exit_profit_pct": profit_pct,
            "capture_ratio": capture_ratio,
            "exit_reason": exit_reason,
            "trailing_activated": self.trailing_activated
        })

        self.in_position = False
        self.active_position_side = None
        self.active_position_qty = 0.0
        self.entry_price = 0.0
        self.wall_vacuum_start_time = 0.0
        self.save_state()
        if self.event_recorder:
            try:
                self.event_recorder.record_fill(self.symbol, "SELL", fill_price, quantity)
            except Exception:
                pass

        self.events_recorded_during_replay.append({
            "type": "FILL_SELL",
            "timestamp": current_sim_time,
            "price": fill_price,
            "qty": quantity,
            "exit_reason": exit_reason,
        })

    def send_trade_signal(self, action: str, symbol: str, price: float, quantity: float, order_type: str = "LIMIT") -> trading_pb2.OrderState:
        """
        Simula el envío de órdenes y de KILL_SWITCH.
        """
        logger.info(f"[SIM-SIGNAL] {action} {quantity} {symbol} @ {price:.6f} ({order_type})")
        current_sim_time = getattr(self, "current_sim_time", time.time())
        order_id = f"sim_ord_{int(current_sim_time * 1000)}"
        order_type_upper = order_type.upper()

        if action == "KILL_SWITCH":
            if not self.in_position:
                return trading_pb2.OrderState(
                    order_id=order_id,
                    status=trading_pb2.OrderState.Status.REJECTED,
                    message="Ignored KILL_SWITCH: no active position"
                )

            exit_qty = quantity if quantity > 0 else self.active_position_qty
            reference_price = self.last_best_bid if self.active_position_side == "BUY" else self.last_best_ask
            if reference_price <= 0:
                reference_price = float(getattr(self, "current_mid", 0.0))
            fill_price = self._apply_adverse_slippage("SELL", reference_price)

            self.post_kill_trackers.append({
                "kill_time": current_sim_time,
                "kill_price": fill_price,
                "price_after_30s": None,
                "price_after_60s": None,
                "price_after_120s": None,
                "price_after_300s": None
            })

            logger.warning("🚨 [SIM-KILL-SWITCH] Posición cerrada por emergencia.")
            self._record_sell_fill(fill_price, exit_qty, current_sim_time, "KILL_SWITCH")
            self.pending_orders.clear()
            self.events_recorded_during_replay.append({
                "type": "KILL_SWITCH",
                "timestamp": current_sim_time,
                "price": fill_price,
                "qty": exit_qty
            })

            return trading_pb2.OrderState(
                order_id="sim_kill",
                status=trading_pb2.OrderState.Status.FILLED,
                filled_quantity=exit_qty,
                message="Simulated Kill Switch Done"
            )

        if order_type_upper == "LIMIT":
            if action == "BUY":
                has_pending_buy = any(o["action"] == "BUY" for o in self.pending_orders)
                if self.in_position or has_pending_buy:
                    logger.info("[SIM-ORDER] Ignored BUY LIMIT: existing position or pending BUY")
                    return trading_pb2.OrderState(
                        order_id=order_id,
                        status=trading_pb2.OrderState.Status.REJECTED,
                        message="Ignored BUY LIMIT: position/pending already exists"
                    )
            elif action == "SELL" and not self.in_position:
                logger.info("[SIM-ORDER] Ignored SELL LIMIT: no active position")
                return trading_pb2.OrderState(
                    order_id=order_id,
                    status=trading_pb2.OrderState.Status.REJECTED,
                    message="Ignored SELL LIMIT: no active position"
                )

            activate_time = current_sim_time + self.order_latency_s
            expires_at = activate_time + self.limit_ttl_s if self.limit_ttl_s > 0 else 0.0
            self.pending_orders.append({
                "order_id": order_id,
                "action": action,
                "price": price,
                "quantity": quantity,
                "timestamp": current_sim_time,
                "activate_time": activate_time,
                "expires_at": expires_at,
            })
            self.limit_orders_submitted += 1
            logger.info(f"⏳ [SIM-ORDER] Pending LIMIT {action}: {quantity} {self.symbol} @ {price:.6f} (lat={self.order_latency_s:.3f}s)")
            return trading_pb2.OrderState(
                order_id=order_id,
                status=trading_pb2.OrderState.Status.PENDING,
                message="Simulated pending LIMIT order"
            )

        if action == "BUY":
            reference_price = self.last_best_ask
            if reference_price <= 0:
                reference_price = price if price > 0 else float(getattr(self, "current_mid", 0.0))
            fill_price = self._apply_adverse_slippage("BUY", reference_price)
            logger.info(f"✓ [SIM-FILL] Immediate MARKET fill for BUY: {quantity} {self.symbol} @ {fill_price:.6f}")
            self._record_buy_fill(fill_price, quantity, current_sim_time)
            self.market_orders_filled += 1
            return trading_pb2.OrderState(
                order_id=order_id,
                status=trading_pb2.OrderState.Status.FILLED,
                filled_quantity=quantity,
                message="Simulated immediate MARKET fill"
            )

        if action == "SELL":
            reference_price = self.last_best_bid
            if reference_price <= 0:
                reference_price = price if price > 0 else float(getattr(self, "current_mid", 0.0))
            fill_price = self._apply_adverse_slippage("SELL", reference_price)
            logger.info(f"✓ [SIM-FILL] Immediate MARKET fill for SELL: {quantity} {self.symbol} @ {fill_price:.6f}")
            self._record_sell_fill(fill_price, quantity, current_sim_time, "SELL")
            self.market_orders_filled += 1
            return trading_pb2.OrderState(
                order_id=order_id,
                status=trading_pb2.OrderState.Status.FILLED,
                filled_quantity=quantity,
                message="Simulated immediate MARKET fill"
            )

        return trading_pb2.OrderState(
            order_id=order_id,
            status=trading_pb2.OrderState.Status.REJECTED,
            message=f"Unsupported action: {action}"
        )

    def check_matching_orders(self, best_bid: float, best_ask: float, current_time: float):
        """
        Simula la ejecución de las órdenes límite pendientes en base a la punta contraria del LOB.
        """
        if not self.pending_orders:
            return

        for order in list(self.pending_orders):
            action = order["action"]
            price = order["price"]
            qty = order["quantity"]
            activate_time = order.get("activate_time", order.get("timestamp", current_time))
            expires_at = order.get("expires_at", 0.0)

            if current_time < activate_time:
                continue

            if expires_at > 0 and current_time > expires_at:
                self.pending_orders.remove(order)
                self.limit_orders_expired += 1
                logger.info(f"⌛ [SIM-ORDER] Expired LIMIT {action}: {qty} {self.symbol} @ {price:.6f}")
                continue
            
            is_filled = False
            fill_price = price
            if action == "BUY":
                # Limit buy: se llena cuando la mejor venta cruza el límite.
                if best_ask > 0 and best_ask <= price:
                    is_filled = True
                    fill_price = min(price, best_ask)
            elif action == "SELL":
                # Limit sell: se llena cuando la mejor compra cruza el límite.
                if best_bid > 0 and best_bid >= price:
                    is_filled = True
                    fill_price = max(price, best_bid)

            if is_filled:
                logger.info(f"✓ [SIM-FILL] {action} Order Filled: {qty} {self.symbol} @ {fill_price:.6f}")
                self.pending_orders.remove(order)
                self.limit_orders_filled += 1
                
                # Simular WebSocket fill event
                if action == "BUY":
                    self._record_buy_fill(fill_price, qty, current_time)
                elif action == "SELL":
                    self._record_sell_fill(fill_price, qty, current_time, "SELL")


class ReplayEngine:
    """
    Motor que lee el log de mercado JSONL y reproduce los ticks
    en el ReplayTradingClient.
    """
    def __init__(
        self,
        symbol: str,
        market_file: str,
        speed: str = "inf",
        initial_capital: float = 1000.0,
        win_threshold_pct: Optional[float] = None,
        order_latency_ms: float = 35.0,
        market_slippage_bps: float = 1.5,
        limit_ttl_s: float = 90.0,
    ):
        self.symbol = symbol
        self.market_file = market_file
        self.speed = speed
        self.initial_capital = initial_capital
        self.order_latency_ms = max(float(order_latency_ms), 0.0)
        self.market_slippage_bps = max(float(market_slippage_bps), 0.0)
        self.limit_ttl_s = max(float(limit_ttl_s), 0.0)
        self.maker_fee_pct = float(os.getenv("TRAILING_MAKER_FEE_PCT", "0.10"))
        self.taker_fee_pct = float(os.getenv("TRAILING_TAKER_FEE_PCT", "0.10"))
        self.roundtrip_fee_pct = self.maker_fee_pct + self.taker_fee_pct

        # Dynamic winner threshold:
        # 1) CLI --win-threshold-pct
        # 2) REPLAY_WIN_THRESHOLD_PCT env
        # 3) maker+taker fee (0.20 by default)
        if win_threshold_pct is not None:
            self.win_threshold_pct = max(win_threshold_pct, 0.0)
        else:
            env_threshold = os.getenv("REPLAY_WIN_THRESHOLD_PCT", "")
            if env_threshold.strip():
                try:
                    self.win_threshold_pct = max(float(env_threshold), 0.0)
                except ValueError:
                    self.win_threshold_pct = self.roundtrip_fee_pct
            else:
                self.win_threshold_pct = self.roundtrip_fee_pct

        self.client = ReplayTradingClient(
            self.symbol,
            order_latency_ms=self.order_latency_ms,
            market_slippage_bps=self.market_slippage_bps,
            limit_ttl_s=self.limit_ttl_s,
        )

    def start(self):
        logger.info(f"Starting Replay Engine for {self.symbol} using file {self.market_file} (speed={self.speed})")
        logger.info(
            "Replay thresholds: maker_fee=%.4f%% taker_fee=%.4f%% roundtrip_fee=%.4f%% win_threshold=%.4f%%",
            self.maker_fee_pct,
            self.taker_fee_pct,
            self.roundtrip_fee_pct,
            self.win_threshold_pct,
        )
        logger.info(
            "Execution realism: order_latency_ms=%.2f market_slippage_bps=%.2f limit_ttl_s=%.2f",
            self.order_latency_ms,
            self.market_slippage_bps,
            self.limit_ttl_s,
        )
        
        if not os.path.exists(self.market_file):
            logger.error(f"Market file not found: {self.market_file}")
            return

        last_ts = 0.0
        sequence = 0

        with open(self.market_file, "r") as f:
            for line in f:
                if not line.strip():
                    continue
                try:
                    snap = json.loads(line)
                except Exception as e:
                    logger.error(f"Error parsing JSON line: {e}")
                    continue

                ts_ms = snap["timestamp"]
                current_time = ts_ms / 1000.0
                self.client.current_sim_time = current_time

                # Control de velocidad / sleep
                if self.speed != "inf" and last_ts > 0.0:
                    delta_t = current_time - last_ts
                    if delta_t > 0:
                        time.sleep(delta_t / float(self.speed))
                
                last_ts = current_time
                sequence += 1

                # Extraer arrays
                bids_data = snap.get("bids", [])
                asks_data = snap.get("asks", [])
                
                bids_prices = np.array([b[0] for b in bids_data], dtype=np.float64)
                bids_qtys = np.array([b[1] for b in bids_data], dtype=np.float64)
                asks_prices = np.array([a[0] for a in asks_data], dtype=np.float64)
                asks_qtys = np.array([a[1] for a in asks_data], dtype=np.float64)

                best_bid = bids_prices[0] if len(bids_prices) > 0 else 0.0
                best_ask = asks_prices[0] if len(asks_prices) > 0 else 0.0
                self.client.last_best_bid = best_bid
                self.client.last_best_ask = best_ask

                # 1. Simular matching de órdenes límite antes del tick
                self.client.check_matching_orders(best_bid, best_ask, current_time)

                # 2. Procesar el tick del order book
                self.client.process_market_tick(
                    bids_prices=bids_prices,
                    bids_qtys=bids_qtys,
                    asks_prices=asks_prices,
                    asks_qtys=asks_qtys,
                    sequence_number=sequence,
                    current_time=current_time
                )

                # 3. Actualizar trackers de post-kill
                nominal_mid = (best_bid + best_ask) / 2.0
                for tracker in list(self.client.post_kill_trackers):
                    if current_time >= tracker["kill_time"] + 30.0 and tracker["price_after_30s"] is None:
                        tracker["price_after_30s"] = nominal_mid
                    if current_time >= tracker["kill_time"] + 60.0 and tracker["price_after_60s"] is None:
                        tracker["price_after_60s"] = nominal_mid
                    if current_time >= tracker["kill_time"] + 120.0 and tracker["price_after_120s"] is None:
                        tracker["price_after_120s"] = nominal_mid
                    if current_time >= tracker["kill_time"] + 300.0 and tracker["price_after_300s"] is None:
                        tracker["price_after_300s"] = nominal_mid
                        analysis = {
                            "type": "POST_KILL_ANALYSIS",
                            "symbol": self.symbol,
                            "kill_price": round(tracker["kill_price"], 6),
                            "price_after_30s": round(tracker["price_after_30s"], 6),
                            "price_after_60s": round(tracker["price_after_60s"], 6),
                            "price_after_120s": round(tracker["price_after_120s"], 6),
                            "price_after_300s": round(tracker["price_after_300s"], 6),
                        }
                        logger.info(json.dumps(analysis))
                        self.client.post_kill_analyses.append(analysis)
                        self.client.post_kill_trackers.remove(tracker)

        # Limpiar trackers no finalizados al acabar el log de mercado
        last_ts_mid = (best_bid + best_ask) / 2.0 if best_bid > 0 else 0.0
        for tracker in self.client.post_kill_trackers:
            p30 = tracker["price_after_30s"] if tracker["price_after_30s"] is not None else last_ts_mid
            p60 = tracker["price_after_60s"] if tracker["price_after_60s"] is not None else last_ts_mid
            p120 = tracker["price_after_120s"] if tracker["price_after_120s"] is not None else last_ts_mid
            p300 = tracker["price_after_300s"] if tracker["price_after_300s"] is not None else last_ts_mid
            analysis = {
                "type": "POST_KILL_ANALYSIS",
                "symbol": self.symbol,
                "kill_price": round(tracker["kill_price"], 6),
                "price_after_30s": round(p30, 6),
                "price_after_60s": round(p60, 6),
                "price_after_120s": round(p120, 6),
                "price_after_300s": round(p300, 6),
            }
            logger.info(json.dumps(analysis))
            self.client.post_kill_analyses.append(analysis)
        self.client.post_kill_trackers.clear()

        if self.client.pending_orders:
            self.client.limit_orders_canceled_eod += len(self.client.pending_orders)
            logger.info(
                "[SIM-ORDER] End-of-replay cancellation for %d pending LIMIT orders",
                len(self.client.pending_orders),
            )
            self.client.pending_orders.clear()

        logger.info(f"Replay finished. Processed {sequence} snapshots.")
        logger.info(f"Simulated events generated: {len(self.client.events_recorded_during_replay)}")
        for ev in self.client.events_recorded_during_replay:
            logger.info(f"  Event: {ev['type']} at simulation time {ev['timestamp']:.2f} @ {ev.get('price')}")

        # Calcular estadísticas finales
        trades = self.client.completed_trades_stats
        total_trades = len(trades)
        trailing_activated_count = sum(1 for t in trades if t["trailing_activated"])
        
        kill_switch_count = sum(1 for t in trades if t["exit_reason"] == "KILL_SWITCH")
        trailing_stop_count = sum(1 for t in trades if t["exit_reason"] in ["TRAILING_STOP", "TRAILING", "TRAIL"])
        take_profit_count = sum(1 for t in trades if t["exit_reason"] in ["TP", "TAKE_PROFIT", "Take Profit", "SELL"])
        stop_loss_count = sum(1 for t in trades if t["exit_reason"] in ["SL", "STOP_LOSS", "Stop Loss"])

        maker_fee_pct = self.maker_fee_pct
        taker_fee_pct = self.taker_fee_pct
        roundtrip_fee_pct = self.roundtrip_fee_pct
        roundtrip_fee_rate = roundtrip_fee_pct / 100.0
        win_threshold_pct = self.win_threshold_pct

        # Enrich per-trade metrics with fee-aware net performance and threshold-based labels.
        for t in trades:
            gross_profit_pct = float(t["exit_profit_pct"])
            net_profit_pct = float(gross_profit_pct - roundtrip_fee_pct)
            t["gross_profit_pct"] = float(gross_profit_pct)
            t["total_fee_pct"] = float(roundtrip_fee_pct)
            t["net_profit_pct"] = float(net_profit_pct)
            t["winner_threshold_pct"] = float(win_threshold_pct)
            t["is_profitable_net"] = bool(net_profit_pct > 0.0)
            t["is_winner"] = bool(net_profit_pct >= win_threshold_pct)
            if t["is_winner"]:
                t["result_class"] = "WINNER"
            elif t["is_profitable_net"]:
                t["result_class"] = "SMALL_GAIN"
            else:
                t["result_class"] = "LOSER"

        avg_holding = np.mean([t["holding_seconds"] for t in trades]) if total_trades > 0 else 0.0
        avg_max_profit = np.mean([t["max_profit_pct"] for t in trades]) if total_trades > 0 else 0.0
        avg_exit_profit_gross = np.mean([t["gross_profit_pct"] for t in trades]) if total_trades > 0 else 0.0
        avg_exit_profit_net = np.mean([t["net_profit_pct"] for t in trades]) if total_trades > 0 else 0.0
        avg_capture = np.mean([t["capture_ratio"] for t in trades]) * 100.0 if total_trades > 0 else 0.0

        winners = [t for t in trades if t["is_winner"]]
        losers = [t for t in trades if t["result_class"] == "LOSER"]
        small_gains = [t for t in trades if t["result_class"] == "SMALL_GAIN"]
        wins = len(winners)
        losses = len(losers)
        small_gain_count = len(small_gains)
        win_rate_pct = (wins / total_trades) * 100.0 if total_trades > 0 else 0.0
        loss_rate_pct = (losses / total_trades) * 100.0 if total_trades > 0 else 0.0
        small_gain_rate_pct = (small_gain_count / total_trades) * 100.0 if total_trades > 0 else 0.0
        avg_winner_pct = np.mean([t["net_profit_pct"] for t in winners]) if winners else 0.0
        avg_loser_pct = np.mean([t["net_profit_pct"] for t in losers]) if losers else 0.0

        gross_profit_pct = sum(t["net_profit_pct"] for t in winners)
        gross_loss_pct = abs(sum(t["net_profit_pct"] for t in losers))
        profit_factor = (gross_profit_pct / gross_loss_pct) if gross_loss_pct > 0 else 0.0
        expectancy_pct = np.mean([t["net_profit_pct"] for t in trades]) if total_trades > 0 else 0.0

        capital = self.initial_capital
        peak_capital = capital
        max_drawdown_pct = 0.0
        max_drawdown_usdt = 0.0
        gross_profit_usdt = 0.0
        gross_loss_usdt = 0.0
        total_fees_paid = 0.0
        max_consecutive_wins = 0
        max_consecutive_losses = 0
        consecutive_wins = 0
        consecutive_losses = 0
        equity_curve = []

        for idx, t in enumerate(trades):
            pct_return = t["gross_profit_pct"] / 100.0
            pnl_usdt = capital * pct_return
            fee_usdt = capital * roundtrip_fee_rate
            net_pnl_usdt = pnl_usdt - fee_usdt
            total_fees_paid += fee_usdt

            if net_pnl_usdt >= 0:
                gross_profit_usdt += net_pnl_usdt
            else:
                gross_loss_usdt += abs(net_pnl_usdt)

            if t["is_winner"]:
                consecutive_wins += 1
                consecutive_losses = 0
            elif t["result_class"] == "LOSER":
                consecutive_losses += 1
                consecutive_wins = 0
            else:
                consecutive_wins = 0
                consecutive_losses = 0

            max_consecutive_wins = max(max_consecutive_wins, consecutive_wins)
            max_consecutive_losses = max(max_consecutive_losses, consecutive_losses)

            capital = capital + net_pnl_usdt
            equity_curve.append({
                "trade_number": idx + 1,
                "capital": round(capital, 4),
            })

            if capital > peak_capital:
                peak_capital = capital

            drawdown_usdt = peak_capital - capital
            drawdown_pct = (drawdown_usdt / peak_capital * 100.0) if peak_capital > 0 else 0.0
            max_drawdown_pct = max(max_drawdown_pct, drawdown_pct)
            max_drawdown_usdt = max(max_drawdown_usdt, drawdown_usdt)

        final_capital = capital
        return_pct = ((final_capital / self.initial_capital) - 1.0) * 100.0 if self.initial_capital > 0 else 0.0

        kill_saved_capital_count = 0
        kill_destroyed_value_count = 0
        kill_neutral_count = 0
        opportunity_cost_values = []
        opportunity_cost_60_values = []
        opportunity_cost_120_values = []
        opportunity_cost_300_values = []

        for pk in self.client.post_kill_analyses:
            kill_price = pk.get("kill_price", 0.0)
            p30 = pk.get("price_after_30s", kill_price)
            p60 = pk.get("price_after_60s", kill_price)
            p120 = pk.get("price_after_120s", kill_price)
            p300 = pk.get("price_after_300s", kill_price)

            if kill_price > 0:
                future_prices = [p30, p60, p120, p300]
                future_max = max(future_prices)
                future_min = min(future_prices)

                if future_max > kill_price:
                    kill_destroyed_value_count += 1
                elif future_min < kill_price:
                    kill_saved_capital_count += 1
                else:
                    kill_neutral_count += 1

                opportunity_cost_values.append(max(0.0, ((future_max - kill_price) / kill_price) * 100.0))
                opportunity_cost_60_values.append(max(0.0, ((p60 - kill_price) / kill_price) * 100.0))
                opportunity_cost_120_values.append(max(0.0, ((p120 - kill_price) / kill_price) * 100.0))
                opportunity_cost_300_values.append(max(0.0, ((p300 - kill_price) / kill_price) * 100.0))
        
        trades_details = []
        for idx, t in enumerate(trades):
            gross_profit_pct = t["gross_profit_pct"]
            net_profit_pct = t["net_profit_pct"]
            trades_details.append({
                "trade_number": idx + 1,
                "side": t.get("side", "BUY"),
                "entry_price": round(t["entry_price"], 6),
                "exit_price": round(t["exit_price"], 6),
                "exit_reason": t["exit_reason"],
                "profit_pct": round(gross_profit_pct, 4),
                "gross_profit_pct": round(gross_profit_pct, 4),
                "total_fee_pct": round(t["total_fee_pct"], 4),
                "net_profit_pct": round(net_profit_pct, 4),
                "winner_threshold_pct": round(win_threshold_pct, 4),
                "is_profitable_net": bool(t["is_profitable_net"]),
                "is_winner": bool(t["is_winner"]),
                "result_class": t["result_class"],
                "max_profit_pct": round(t["max_profit_pct"], 4),
                "profit_at_kill_pct": round(gross_profit_pct, 4) if t["exit_reason"] == "KILL_SWITCH" else 0.0,
                "profit_at_kill_net_pct": round(net_profit_pct, 4) if t["exit_reason"] == "KILL_SWITCH" else 0.0,
            })
            
        summary = {
            "total_trades": total_trades,
            "wins": wins,
            "losses": losses,
            "small_gains": small_gain_count,
            "win_rate_pct": round(win_rate_pct, 4),
            "loss_rate_pct": round(loss_rate_pct, 4),
            "small_gain_rate_pct": round(small_gain_rate_pct, 4),
            "avg_winner_pct": round(avg_winner_pct, 4),
            "avg_loser_pct": round(avg_loser_pct, 4),
            "profit_factor": round(profit_factor, 4),
            "expectancy_pct": round(expectancy_pct, 6),
            "maker_fee_pct": round(maker_fee_pct, 4),
            "taker_fee_pct": round(taker_fee_pct, 4),
            "roundtrip_fee_pct": round(roundtrip_fee_pct, 4),
            "winner_threshold_pct": round(win_threshold_pct, 4),
            "gross_profit_usdt": round(gross_profit_usdt, 4),
            "gross_loss_usdt": round(gross_loss_usdt, 4),
            "net_profit_usdt": round(final_capital - self.initial_capital, 4),
            "total_fees_paid": round(total_fees_paid, 4),
            "max_drawdown_pct": round(max_drawdown_pct, 4),
            "max_drawdown_usdt": round(max_drawdown_usdt, 4),
            "max_consecutive_wins": max_consecutive_wins,
            "max_consecutive_losses": max_consecutive_losses,
            "kill_switch_count": kill_switch_count,
            "kill_saved_capital_count": kill_saved_capital_count,
            "kill_destroyed_value_count": kill_destroyed_value_count,
            "kill_neutral_count": kill_neutral_count,
            "opportunity_cost_avg_pct": round(np.mean(opportunity_cost_values), 6) if opportunity_cost_values else 0.0,
            "opportunity_cost_60s_avg_pct": round(np.mean(opportunity_cost_60_values), 6) if opportunity_cost_60_values else 0.0,
            "opportunity_cost_120s_avg_pct": round(np.mean(opportunity_cost_120_values), 6) if opportunity_cost_120_values else 0.0,
            "opportunity_cost_300s_avg_pct": round(np.mean(opportunity_cost_300_values), 6) if opportunity_cost_300_values else 0.0,
            "initial_capital": round(self.initial_capital, 4),
            "final_capital": round(final_capital, 4),
            "return_pct": round(return_pct, 4),
            "trailing_activated": trailing_activated_count,
            "avg_holding_time": round(avg_holding, 2),
            "avg_max_profit_pct": round(avg_max_profit, 4),
            "avg_exit_profit_pct": round(avg_exit_profit_gross, 4),
            "avg_exit_profit_net_pct": round(avg_exit_profit_net, 4),
            "avg_capture_ratio": round(avg_capture, 1),
            "execution_model": {
                "order_latency_ms": round(self.order_latency_ms, 4),
                "market_slippage_bps": round(self.market_slippage_bps, 4),
                "limit_ttl_s": round(self.limit_ttl_s, 4),
                "limit_orders_submitted": int(self.client.limit_orders_submitted),
                "limit_orders_filled": int(self.client.limit_orders_filled),
                "limit_orders_expired": int(self.client.limit_orders_expired),
                "limit_orders_canceled_eod": int(self.client.limit_orders_canceled_eod),
                "market_orders_filled": int(self.client.market_orders_filled),
                "pending_orders_open_at_end": int(len(self.client.pending_orders)),
            },
            "trade_result_definition": "WINNER if net_profit_pct >= winner_threshold_pct; LOSER if net_profit_pct < 0; SMALL_GAIN otherwise.",
            "exit_reason_distribution": {
                "KILL_SWITCH": kill_switch_count,
                "TRAILING_STOP": trailing_stop_count,
                "TAKE_PROFIT": take_profit_count,
                "STOP_LOSS": stop_loss_count
            },
            "equity_curve": equity_curve,
            "trades_details": trades_details
        }
        logger.info(json.dumps(summary, indent=2))
        return summary
